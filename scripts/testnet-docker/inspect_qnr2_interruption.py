#!/usr/bin/env python3
"""Describe one interrupted local run. Never produce an acceptance result."""

import argparse
from bisect import bisect_left
from collections import Counter
from hashlib import sha256
from itertools import groupby
import json
from pathlib import Path
import re

from check_qnr2_concurrent import storage_arguments, unique, valid_storage
from check_qnr2_live import require
from check_qnr2_sustained import (HIGH_RATE, LANES, LONG_SECONDS, MICROS, RATE, TARGET, TWO_HOURS,
                                  Workload, check_height_marker, select_workload)


SHA256 = re.compile("[0-9a-f]{64}")
ACKS = ("admitted", "unknown", "rejected", "mismatch")
CLOCKS = ("SentUS", "AckUS", "IncludedUS", "ConfirmedUS")
NUMERIC = ("Index", "Height", "Fee", *CLOCKS)
FIELDS = {*NUMERIC, "Hash", "Status"}


def decode(data):
    obj = json.loads(data, object_pairs_hook=unique)
    require(type(obj) is dict, "expected JSON object")
    return obj


def metadata(path):
    with path.open("rb") as stream:
        data = stream.read(1025)
    require(len(data) <= 1024, "oversized metadata")
    return decode(data)


def workload_for(seconds, target_tps):
    if type(target_tps) is int and target_tps == TARGET:
        require(type(seconds) is int and seconds in (LONG_SECONDS, TWO_HOURS), "invalid duration")
        return Workload(TARGET, RATE, LANES)
    return select_workload(target_tps, seconds)


def read_metadata(directory, pin, seconds=None, *, resident_index=False, packed_journal=False,
                  height_journal=False, trim_observer_wal=False, target_tps=TARGET):
    require(valid_storage(resident_index, packed_journal, height_journal), "invalid height journal options")
    seconds = LONG_SECONDS if seconds is None else seconds
    workload = workload_for(seconds, target_tps)
    require(SHA256.fullmatch(pin), "invalid external manifest pin")
    require(metadata(directory / "run-status.json") == {"outcome": "incomplete"},
            "expected an incomplete run")
    offset = 44 + 4 * (1952 + 8 + 32)
    size = offset + 4 + workload.lanes * 57
    with (directory / "manifest.bin").open("rb") as stream:
        manifest = stream.read(size + 1)
    require(len(manifest) == size and manifest[:4] == b"QNR2" and
            int.from_bytes(manifest[offset:offset + 4], "little") == workload.lanes and
            sha256(manifest).hexdigest() == pin, "wrong manifest")
    with (directory / "events.jsonl").open("rb") as stream:
        line = stream.readline(65537)
        require(len(line) <= 65536, "oversized ready event")
        ready = decode(line)
        check_height_marker(ready, height_journal)
        # Interrupted runs may stop before any audits. Check each profile
        # that was actually recorded without assuming a complete timeline.
        while line := stream.readline(65537):
            require(len(line) <= 65536, "oversized event")
            try:
                event = decode(line)
            except json.JSONDecodeError:
                if not line.endswith(b"\n"):
                    break  # A crash can leave one unfinished final line.
                raise
            require(event["kind"] != "ready", "repeated ready event")
            selected = event["kind"] in ("load", "replica", "cold_replica")
            check_height_marker(event, height_journal and selected)
            if selected:
                require(event.get("resident_index", False) is resident_index and
                        event.get("packed_journal", False) is packed_journal and
                        event.get("trim_observer_wal", False) is trim_observer_wal,
                        "unexpected recorded storage profile")
    compact = seconds != 30
    require(ready["kind"] == "ready" and ready["manifest_sha256"] == pin and
            ready["policy"] == "fifo" and ready["compact_validators"] is compact and
            ready["cold_restart"] is compact, "wrong ready event")
    require((directory / "benchmark.json").is_file() and (directory / "transactions.jsonl").is_file(),
            "missing driver evidence, send and confirmation counts are unknown")
    bench = metadata(directory / "benchmark.json")
    require(ready.get("packed_journal", False) is packed_journal, "unexpected replica journal profile")
    require(ready.get("trim_observer_wal", False) is trim_observer_wal and (not trim_observer_wal or compact),
            "unexpected observer WAL profile")
    fields = {"seconds", "rate", "elapsed_us", *workload.markers()}
    if resident_index:
        fields.add("resident_index")
    require(set(bench) == fields and bench.get("resident_index", False) is resident_index and
            ready.get("resident_index", False) is resident_index, "unexpected benchmark or index profile")
    for obj, key in ((bench, "seconds"), (ready, "duration")):
        workload.check_markers(obj)
        require(type(obj["rate"]) is int and obj["rate"] == workload.rate and
                type(obj[key]) is int and obj[key] == seconds, "wrong long profile")
    elapsed = bench["elapsed_us"]
    require(type(elapsed) is int and 0 < elapsed < 2**63, "invalid observation duration")
    return elapsed


def receipts(path):
    with path.open("rb") as stream:
        while line := stream.readline(1025):
            require(len(line) <= 1024, "oversized receipt")
            yield decode(line)


def slowest(times, elapsed, seconds=None, target_tps=TARGET):
    """Sweep complete minutes through the final fractional second."""
    width = 60 * MICROS
    seconds = LONG_SECONDS if seconds is None else seconds
    last = min(elapsed, seconds * MICROS) - width
    if last < 0:
        return None
    times = sorted(times)
    best = (bisect_left(times, width), 0)
    # Only moving past a group on the left can lower the count.
    for t, _ in groupby(times):
        if t >= last:
            break
        start = t + 1
        best = min(best, (bisect_left(times, start + width) - bisect_left(times, start), start))
    count, start = best
    return dict(start_us=start, end_us=start + width, confirmed=count,
                confirmed_tps=round(count / 60, 3), below_target=count < target_tps * 60)


def due(index, workload):
    return index * MICROS // workload.rate


def boundary(index, parent, elapsed, workload):
    # offer waits for the slot before checking the lane or cancellation.
    # The driver joins it before writing the elapsed duration.
    slot = due(index, workload)
    require(slot <= elapsed, "first unsent slot is in the future")
    result = dict(index=index, due_us=slot, lane=index % workload.lanes, parent=None)
    if parent is not None:
        sent = parent["SentUS"]
        confirmed = parent["ConfirmedUS"]
        result["parent"] = dict(index=parent["Index"], status=parent["Status"],
                                sent_us=sent, send_delay_us=sent - due(parent["Index"], workload),
                                time_to_reuse_at_send_us=slot - sent,
                                height=parent["Height"] or None,
                                included_us=parent["IncludedUS"] or None,
                                confirmed_us=confirmed or None,
                                confirmed_by_due=bool(confirmed and confirmed <= slot))
    return result


def peak_rpc(changes):
    """Count observed half-open send-to-response intervals at microsecond resolution."""
    active = peak = 0
    for t in sorted(changes):
        active += changes[t]
        peak = max(peak, active)
    require(peak <= 32, "RPC overlap exceeds the worker limit")
    return peak


def check_blocks(blocks):
    """The driver can fail while signing a child inside the last batch."""
    previous = 0
    for height in sorted(blocks):
        observations = blocks[height]
        # Each transfer in this profile consumes exactly one input.
        require(len(observations) <= 128, "block exceeds the input limit")
        stamps = {final for _, final in observations if final}
        require(len(stamps) <= 1, f"conflicting successor times at height {height}")
        first, last = min(observations)[0], max(observations)[0]
        stamp = next(iter(stamps), 0)
        require(previous <= first and (not stamp or stamp >= last), "out-of-order block observations")
        pending = [seen for seen, final in observations if not final]
        if pending:
            require(height == max(blocks), "missing earlier successor")
            if stamp:
                # Inclusion order can tie at microsecond resolution.
                require(max(seen for seen, final in observations if final) <= min(pending),
                        "non-prefix confirmation times")
                return height
        previous = stamp
    return None


def summarize(rows, elapsed, seconds=None, *, target_tps=TARGET):
    lanes, hashes, blocks = {}, set(), {}
    acks, included, confirmed = Counter(), Counter(), Counter()
    changes = Counter()
    times = []
    seconds = LONG_SECONDS if seconds is None else seconds
    workload = workload_for(seconds, target_tps)
    total = workload.rate * seconds
    first_unsent = None
    failed_parent = None
    signing = {}
    count = 0
    for i, r in enumerate(rows):
        require(i < total and set(r) == FIELDS and all(type(r[k]) is int and 0 <= r[k] < 2**63
                for k in NUMERIC) and r["Index"] == i, f"invalid receipt at index {i}")
        status, tx = r["Status"], r["Hash"]
        sent, ack, seen, final = (r[k] for k in CLOCKS)
        height = r["Height"]
        parent = lanes.get(i % workload.lanes)
        require(type(tx) is str and status in (*ACKS, "unsent"), f"invalid status or hash at {i}")
        if tx:
            require(SHA256.fullmatch(tx) and tx not in hashes and r["Fee"] == 8 << (i % 3),
                    f"invalid hash or fee at {i}")
            hashes.add(tx)
            require(parent is None or parent["ConfirmedUS"], f"unconfirmed input at {i}")
        else:
            require(status == "unsent" and i >= workload.lanes and not r["Fee"], f"missing spend at {i}")
            if parent["ConfirmedUS"]:
                # follow can exit after recording the parent's timestamp,
                # before storing the new spend. That stops the replay.
                require(failed_parent is None, "multiple missing follow-up spends")
                failed_parent = parent
        count += 1
        lanes[i % workload.lanes] = r
        if status == "unsent":
            require(not (sent or ack or seen or final or height), f"activity on unsent slot {i}")
            if first_unsent is None:
                first_unsent = boundary(i, parent, elapsed, workload)
            continue
        require(first_unsent is None and due(i, workload) <= sent <= ack <= elapsed and ack > 0,
                f"invalid offer at {i}")
        if parent is not None:
            require(sent >= parent["ConfirmedUS"] and (not height or height >= parent["Height"] + 2),
                    f"early lane reuse at {i}")
        acks[status] += 1
        changes[sent] += 1
        changes[ack] -= 1
        if not seen:
            require(not height and not final, f"missing inclusion at {i}")
            continue
        require(height > 1 and sent <= seen <= elapsed and (not final or seen <= final <= elapsed),
                f"invalid observation at {i}")
        blocks.setdefault(height, []).append((seen, final))
        included[status] += 1
        if final:
            confirmed[status] += 1
            times.append(final)
            if i + workload.lanes < total:
                signing[height] = max(signing.get(height, 0), seen)

    require(count == total, "truncated receipts")
    partial = check_blocks(blocks)
    if partial is not None:
        # An interruption within a batch requires a follow-up signing
        # or lane publication at its last recorded confirmation.
        require(signing.get(partial) == max(seen for seen, final in blocks[partial] if final),
                "partial batch without a scheduled follow-up")
    if failed_parent is not None:
        last = max(blocks)
        require(failed_parent["Height"] == last and failed_parent["IncludedUS"] ==
                max(seen for seen, final in blocks[last] if final), "missing earlier follow-up spend")
    sent, seen, final = sum(acks.values()), sum(included.values()), len(times)
    return dict(outcome="incomplete", accepted=False, signed_replay=False, elapsed_us=elapsed,
                sent=sent, unsent=total - sent, included=seen, confirmed=final,
                no_observed_inclusion=sent - seen, included_without_confirmation=seen - final,
                partial_confirmation_height=partial, peak_rpc_overlap=peak_rpc(changes),
                by_ack={k: dict(sent=acks[k], included=included[k], confirmed=confirmed[k]) for k in ACKS},
                first_unsent=first_unsent, slowest_complete_minute=slowest(times, elapsed, seconds, target_tps))


def inspect(directory, pin, seconds=None, *, resident_index=False, packed_journal=False,
            height_journal=False, trim_observer_wal=False, target_tps=TARGET):
    seconds = LONG_SECONDS if seconds is None else seconds
    elapsed = read_metadata(directory, pin, seconds, resident_index=resident_index, packed_journal=packed_journal,
                            height_journal=height_journal, trim_observer_wal=trim_observer_wal, target_tps=target_tps)
    result = summarize(receipts(directory / "transactions.jsonl"), elapsed, seconds, target_tps=target_tps)
    if seconds == TWO_HOURS or target_tps == HIGH_RATE.target:
        result["window_seconds"] = seconds
    if target_tps == HIGH_RATE.target:
        result.update(**HIGH_RATE.markers(), offered_tps=HIGH_RATE.rate,
                      unconfirmed_sends=result["sent"] - result["confirmed"])
    if resident_index:
        result["resident_index"] = True
    if packed_journal:
        result["packed_journal"] = True
    if height_journal:
        result["height_journal"] = True
    if trim_observer_wal:
        # Startup intent alone cannot establish reclamation after recovery.
        result["trim_observer_wal_requested"] = True
    return dict(result, manifest_sha256=pin)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--manifest-pin", required=True)
    storage_arguments(parser)
    parser.add_argument("--trim-observer-wal", action="store_true",
                        help="require the observer cleanup request at startup")
    parser.add_argument("--seconds", type=int, choices=(30, 300, LONG_SECONDS, TWO_HOURS))
    parser.add_argument("--target-tps", type=int, choices=(TARGET, HIGH_RATE.target), default=TARGET)
    args = parser.parse_args()
    if not valid_storage(args.resident_index, args.packed_journal, args.height_journal):
        parser.error("--height-journal requires --resident-index and --packed-journal")
    if args.target_tps == HIGH_RATE.target and args.seconds is None:
        parser.error("--target-tps 200 requires an explicit --seconds")
    try:
        report = inspect(args.directory, args.manifest_pin, args.seconds, resident_index=args.resident_index,
                         packed_journal=args.packed_journal, height_journal=args.height_journal,
                         trim_observer_wal=args.trim_observer_wal,
                         target_tps=args.target_tps)
    except (ValueError, KeyError, OSError, RecursionError) as error:
        parser.error(str(error))
    print(json.dumps(report, sort_keys=True))


if __name__ == "__main__":
    main()
