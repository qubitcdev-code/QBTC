#!/usr/bin/env python3
"""Reconcile sustained QNR2 receipts after signed verify-sustain replay."""

import argparse
from bisect import bisect_left, bisect_right
from hashlib import sha256
from itertools import islice
import json
import math
from pathlib import Path
import re

from check_qnr2_concurrent import reconcile, timings, transaction
from check_qnr2_live import digest, require, resources, rows, summary, timestamp


RATE = 110
LANES = 1024
SECONDS = 300
LONG_SECONDS = 1800
FULL_RUNS = (SECONDS, LONG_SECONDS)
LONG_COLD_LIMIT = 1800
START_FREE = 24 << 30
START_MEMORY = 2 << 30
RESERVE_FREE = 3 << 30
RESERVE_MEMORY = 512 << 20
TARGET = 100
MICROS = 1_000_000


class Lanes:
    """Derive successive outpoints from the expected bodies in execution order."""

    def __init__(self):
        self.tips = {}

    def spend(self, row, net, owners):
        i = row["Index"]
        lane = i % LANES
        if i < LANES:
            require(lane not in self.tips, "repeated genesis spend")
            _, body, slot, amount, fee = transaction(i, LANES, net, owners)
            source = 0
        else:
            require(lane in self.tips, "missing predecessor")
            parent, point, source, amount = self.tips[lane]
            require(i == parent["Index"] + LANES and row["Height"] >= parent["Height"] + 2 and
                    row["SentUS"] >= parent["ConfirmedUS"], "lane reused before confirmation")
            slot = (source + 1) % 4
            fee = (8, 16, 32)[i % 3]
            body = (b"QNR2\x02\0" + net + b"\x01\0" + point + bytes(4) + b"\x01\0" +
                    (amount - fee).to_bytes(16, "little") + b"\x01" + owners[slot])
        self.tips[lane] = (row, digest(b"tx", body), slot, amount - fee)
        return body, source, slot, amount, fee


def windows(receipts, seconds, elapsed):
    """Use integer comparisons on all intervals, including the drain."""
    require(seconds in (30, *FULL_RUNS), "unexpected sustained duration")
    require(len(receipts) == RATE * seconds, "incomplete workload")
    require(all(r["Status"] == "admitted" and r["SentUS"] < seconds * MICROS for r in receipts),
            "unacknowledged or late offer")
    width = min(60, seconds)
    intervals = []
    clocks = [sorted(row[field] for row in receipts) for field in ("SentUS", "IncludedUS", "ConfirmedUS")]
    for start in range(0, seconds, width):
        end = start + width
        sent, included, confirmed = (bisect_left(times, end * MICROS) - bisect_left(times, start * MICROS)
                                     for times in clocks)
        outstanding = bisect_left(clocks[0], end * MICROS) - bisect_left(clocks[2], end * MICROS)
        intervals.append(dict(start=start, end=end, sent=sent, included=included, confirmed=confirmed,
                              confirmed_tps=round(confirmed / width, 3), outstanding=outstanding))
        if seconds in FULL_RUNS:
            require(confirmed >= TARGET * width, f"only {confirmed} confirmations in [{start}, {end})")
    if seconds in FULL_RUNS:
        require(len(receipts) * MICROS >= TARGET * elapsed, "throughput below target with drain")
    return intervals


def slowest_minute(receipts, seconds):
    return slowest_window(sorted(r["ConfirmedUS"] for r in receipts), seconds, 60)


def slowest_window(times, seconds, span):
    """Find the exact minimum over sorted, integer microsecond confirmations."""
    width = span * MICROS
    last = seconds * MICROS - width
    require(width > 0 and last >= 0, "need a full interval")
    # Moving forward can only reduce the count when confirmations leave
    # the left edge. Crossing the right edge can only add confirmations.
    candidates = {0} | {t + 1 for t in times if 0 <= t < last}
    count, start = min((bisect_left(times, s + width) - bisect_left(times, s), s)
                       for s in candidates)
    return dict(start_us=start, end_us=start + width, confirmed=count,
                confirmed_tps=round(count / span, 3))


def diagnostics(receipts):
    """Describe batching and latency drift after all acceptance checks."""
    times = sorted(row["ConfirmedUS"] for row in receipts)
    intervals = []
    for span in (1, 5, 10, 15, 30, 60):
        edges = [bisect_left(times, t * MICROS) for t in range(0, LONG_SECONDS + 1, span)]
        counts = [end - start for start, end in zip(edges, edges[1:])]
        intervals.append(dict(seconds=span, rolling_minimum=slowest_window(times, LONG_SECONDS, span),
                              aligned=len(counts), empty=counts.count(0),
                              below_target=sum(n < span * TARGET for n in counts)))
    latency = []
    for start in range(0, LONG_SECONDS, 300):
        end = start + 300
        batch = [r for r in receipts if start * MICROS <= r["ConfirmedUS"] < end * MICROS]
        # Each accepted minute contains at least 6,000 confirmations.
        latency.append(dict(start=start, end=end, confirmed=len(batch),
                            ack_ms=summary([(r["AckUS"] - r["SentUS"]) / 1000 for r in batch]),
                            inclusion_ms=summary([(r["IncludedUS"] - r["SentUS"]) / 1000 for r in batch]),
                            successor_ms=summary([(r["ConfirmedUS"] - r["IncludedUS"]) / 1000 for r in batch]),
                            confirmation_ms=summary([(r["ConfirmedUS"] - r["SentUS"]) / 1000 for r in batch])))
    return dict(windows=intervals, latency=latency,
                confirmed_in_drain=len(times) - bisect_left(times, LONG_SECONDS * MICROS))


def performance(receipts, seconds, elapsed):
    result = timings(receipts, RATE, seconds, elapsed)
    intervals = windows(receipts, seconds, elapsed)
    full = seconds in FULL_RUNS
    result.update(windows=intervals, profile="sustained" if full else "smoke",
                  sustained_100_tps=full, lanes=LANES)
    if full:
        result["slowest_minute"] = slowest_minute(receipts, seconds)
    if seconds == LONG_SECONDS:
        require(result["slowest_minute"]["confirmed"] >= TARGET * 60, "rolling minute below target")
        confirmed = sorted(row["ConfirmedUS"] for row in receipts)
        sent = sorted(row["SentUS"] for row in receipts)
        # Group completions and sends observed on the same microsecond.
        result["peak_unconfirmed"] = max(n - bisect_right(confirmed, t) for n, t in enumerate(sent, 1))
    return result


def check_observations(events, elapsed, pin, started):
    """Cross-check one continuous host timeline independently of the driver."""
    steps = [e for e in events if e["kind"] != "stats"]
    require([e["kind"] for e in steps] ==
            ["ready", "load", "finished", "shutdown"] + ["replica"] * 5 +
            ["cold_start", "cold_stopped"] + ["cold_replica"] * 5 + ["limits"], "incomplete long run")
    require(all(math.isfinite(e["elapsed"]) for e in events) and
            all(a["elapsed"] <= b["elapsed"] for a, b in zip(events, events[1:])), "nonmonotonic observations")
    ready, load, finished, stopped = steps[:4]
    limits = steps[-1]
    require(ready["duration"] == load["seconds"] == LONG_SECONDS and ready["manifest_sha256"] == pin and
            ready["policy"] == load["policy"] == "fifo" and ready["rate"] == load["rate"] == RATE and
            all(re.fullmatch("[0-9a-f]{64}", ready[key]) for key in ("node_sha256", "load_sha256")),
            "wrong long run profile")
    require(ready["time"] <= started <= load["time"] <= started + 5, "inconsistent load start")
    for event in (ready, finished):
        heights = event["heights"]
        require(len(heights) == 5 and all(type(h) is int and h >= 2 for h in heights)
                and max(heights) - min(heights) <= 2, "inconsistent node heights")
    require(min(finished["heights"]) > max(ready["heights"]), "missing node progress")
    names = ready["nodes"]
    require(len(names) == len(set(names)) == 5 and names == stopped["nodes"] ==
            steps[9]["nodes"] == steps[10]["nodes"], "changed cold restart group")
    for key, initial, reserve in (("free_bytes", START_FREE, RESERVE_FREE),
                                  ("available_bytes", START_MEMORY, RESERVE_MEMORY)):
        low = limits["min_" + key]
        require(type(low) is type(ready[key]) is int and ready[key] >= initial and reserve <= low <= ready[key],
                "inadequate resource reserve")
    observed = finished["elapsed"] - load["elapsed"]
    # The driver starts before the controller notices its marker. Translate
    # that one local offset once. All subsequent boundaries use monotonic time.
    start = load["elapsed"] - (load["time"] - started)
    end = start + LONG_SECONDS
    host = finished["elapsed"] - start
    require(abs(finished["observed_seconds"] - observed) <= 1 and
            elapsed / MICROS - 1 <= host <= elapsed / MICROS + 120, "inconsistent host interval")
    samples = [e for e in events if e["kind"] == "stats"]
    running = samples[1:-1]
    active = [e for e in running if start <= e["elapsed"] < end]
    require(len(active) >= 180 and samples[0]["phase"] == "before" and samples[-1]["phase"] == "after" and
            ready["elapsed"] <= samples[0]["elapsed"] <= start <= load["elapsed"] <= running[0]["elapsed"] and
            running[-1]["elapsed"] <= samples[-1]["elapsed"] <= finished["elapsed"] and
            all(e["phase"] == "running" for e in running), "incomplete resource samples")
    require(active[0]["elapsed"] - start <= 45 and end - active[-1]["elapsed"] <= 45 and
            all(0 < b["elapsed"] - a["elapsed"] <= 45 for a, b in zip(running, running[1:])), "sampling gap")
    for e in samples:
        for key in ("data_bytes", "rss_kib", "heights", "log_bytes"):
            values = e[key]
            require(len(values) == 5 and all(type(v) is int and v >= 0 for v in values),
                    "invalid resource observations")
        require(type(e["free_bytes"]) is type(e["available_bytes"]) is int and
                e["free_bytes"] >= limits["min_free_bytes"] and e["available_bytes"] >= limits["min_available_bytes"]
                and min(e["data_bytes"]) > 0
                and sorted(v.split()[0] for v in e["usage"]) == sorted(names), "incomplete node sample")
    resources(samples)
    return dict(samples=len(active), min_free_bytes=limits["min_free_bytes"],
                min_available_bytes=limits["min_available_bytes"], observed_seconds=host)


def check_inventory(directory, result, *, long_run=False):
    from qnr2_retention import check_overlap, validate_store
    stores = json.loads((directory / "compact.json").read_text())
    events = list(rows(directory / "events.jsonl"))
    replicas = [e for e in events if e["kind"] == "replica"]
    require(events[0]["kind"] == "ready" and events[0]["compact_validators"] is True and
            len(stores) == len(replicas) == 5, "incomplete compact profile")
    signed = [item["Commit"]["block_id"]["hash"].lower() for item in rows(directory / "blocks.jsonl")]
    next_block = json.loads((directory / "node4.json").read_text())["Commit"]
    require(len(signed) == result["height"] and int(next_block["height"]) == len(signed)+1,
            "wrong inventory checkpoint")
    signed.append(next_block["block_id"]["hash"].lower())
    checked = []
    for i, (item, event) in enumerate(zip(stores, replicas)):
        store = validate_store(item, signed, i == 4)
        require(event["node"] == i and event["result"] ==
                f"durable={store['tip']} verified={result['height']} root={result['app_hash']}",
                "wrong replica for inventory")
        checked.append(store)
    check_overlap(stores)
    if long_run:
        # All five successors were collected before the final live status.
        # The nodes can still commit more blocks as they stop.
        samples = [e["heights"] for e in events if e["kind"] == "finished"]
        require(len(samples) == 1 and len(samples[0]) == 5 and
                all(type(h) is int and len(signed) <= h <= s["tip"] for h, s in zip(samples[0], checked)),
                "final height outside signed and durable bounds")
    return checked


def check_cold(directory, result, timeout=600):
    from qnr2_retention import check_overlap, validate_store, validate_tail

    previous = json.loads((directory / "compact.json").read_text())
    record = json.loads((directory / "cold.json").read_text())
    stores, tails, heights = record["stores"], record["tails"], record["heights"]
    events = list(rows(directory / "events.jsonl"))
    replicas = [e for e in events if e["kind"] == "cold_replica"]
    elapsed = record["elapsed_ns"]
    require(events[0].get("cold_restart") is True and len(tails) == 4 and
            len(stores) == len(replicas) == len(heights) == 5, "incomplete cold inventory")
    target = max(s["tip"] for s in previous) + 3
    require(type(elapsed) is int and 0 < elapsed <= timeout * 10**9 and
            all(type(h) is int and h >= target for h in heights) and
            max(heights) - min(heights) <= 2, "missing cold progress")
    if timeout == LONG_COLD_LIMIT:
        start, stop = [e for e in events if e["kind"] in ("cold_start", "cold_stopped")]
        require(start["target"] == target and stop["heights"] == heights and stop["elapsed_ns"] == elapsed
                and stop["elapsed"] - start["elapsed"] >= elapsed / 10**9, "inconsistent cold observations")
    # check_inventory has authenticated the link to H+1 through the
    # original archive. Later intersections are local observations.
    summary = []
    for i, (item, event) in enumerate(zip(stores, replicas)):
        store = validate_store(item, previous[4]["hashes"], i == 4)
        require(store["tip"] >= heights[i] and event["node"] == i and event["result"] ==
                f"durable={store['tip']} verified={result['height']} root={result['app_hash']}",
                "wrong reopened ledger")
        if i < 4:
            removed = validate_tail(tails[i])
            before = previous[i]["bytes"]["cs.wal"]
            after = store["bytes"]["cs.wal"]
            require(removed <= sum(tails[i]["before"].values()) <= before and
                    sum(tails[i]["after"].values()) <= after < before, "invalid WAL reduction")
            store.update(sealed_bytes_removed=removed, wal_bytes_saved=before-after)
        summary.append(store)
    check_overlap(previous + stores)
    return dict(elapsed_ns=elapsed, heights=heights, stores=summary)


def check_index_profile(events, bench, resident_index, cold, report=None):
    """The live driver records its actual index. The controller checks each reopened store."""
    require(bench.get("resident_index", False) is resident_index, "wrong live replay index")
    selected = [e for e in events if e["kind"] in ("ready", "load", "replica", "cold_replica")]
    require(all(e.get("resident_index", False) is resident_index for e in selected), "wrong replica index profile")
    if resident_index:
        replicas = ["replica"] * 5 + (["cold_replica"] * 5 if cold else [])
        require([e["kind"] for e in selected] == ["ready", "load", *replicas] and
                all(type(e["node"]) is int and e["node"] == i % 5 for i, e in enumerate(selected[2:])),
                "incomplete resident index observations")
        for event in selected[2:]:
            match = re.fullmatch(r"durable=(\d+) verified=(\d+) root=([0-9a-f]{64})", event.get("result", ""))
            require(match and int(match[1]) >= int(match[2]) == report["height"] and match[3] == report["app_hash"],
                    "wrong resident replica checkpoint")


def check_index_publication(directory, resident_index):
    for name in ("summary.json", "resources.json"):
        path = directory / name
        if resident_index or path.exists():
            require(path.is_file() and 0 < path.stat().st_size <= 16 << 20 and
                    json.loads(path.read_text()).get("resident_index", False) is resident_index,
                    f"wrong index profile in {name}")


def check(directory, seconds, compact=False, cold=False, *, include_diagnostics=False, resident_index=False):
    require(not cold or compact, "cold recovery requires compact validators")
    require(not include_diagnostics or seconds == LONG_SECONDS, "diagnostics require the long run")
    events = directory / "events.jsonl"
    require(seconds in (30, *FULL_RUNS), "unexpected sustained duration")
    if seconds == LONG_SECONDS:
        require(compact and cold and events.is_file() and (directory / "collected").is_file()
                and (directory / "started").is_file(),
                "long run requires compact validators and cold recovery evidence")
    timeline = list(rows(events)) if events.exists() else []
    if events.exists():
        ready = timeline[0] if timeline else {}
        require(ready.get("kind") == "ready" and ready.get("compact_validators", False) is compact and
                ready.get("cold_restart", False) is cold, "storage profile mismatch")
    bench = json.loads((directory / "benchmark.json").read_text())
    index_report = json.loads((directory / "report.json").read_text()) if resident_index else None
    check_index_profile(timeline, bench, resident_index, cold, index_report)
    require(type(bench["rate"]) is int and bench["rate"] == RATE and
            type(bench["seconds"]) is int and bench["seconds"] == seconds, "wrong sustained profile")
    # Reject extra records without reading an unbounded receipt stream.
    # The much larger signed block archive is streamed by reconcile and check_inventory.
    receipts = list(islice(rows(directory / "transactions.jsonl"), RATE * seconds + 1))
    elapsed = bench["elapsed_us"]
    result = performance(receipts, seconds, elapsed)
    if resident_index:
        result["resident_index"] = True
    if seconds == LONG_SECONDS:
        pin = sha256((directory / "manifest.bin").read_bytes()).hexdigest()
        started = timestamp((directory / "started").read_text().strip())
        result["observations"] = check_observations(timeline, elapsed, pin, started)
    result = reconcile(directory, receipts, LANES, Lanes().spend, result)
    if seconds == LONG_SECONDS:
        report = json.loads((directory / "report.json").read_text())
        require(result["fees"] == 3_696_000 == result["credits"] + result["burned"], "wrong total charges")
        result.update(balances=report["balances"], live_atoms=report["live"], subsidies=report["subsidies"],
                      credited_atoms_by_slot=report["fees"])
    if compact:
        require(seconds in FULL_RUNS, "compact storage needs a full sustained run")
        result["stores"] = check_inventory(directory, result, long_run=seconds == LONG_SECONDS)
        if cold:
            result["cold"] = check_cold(directory, result, LONG_COLD_LIMIT if seconds == LONG_SECONDS else 600)
    if include_diagnostics:
        result["diagnostics"] = diagnostics(receipts)
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--seconds", type=int, choices=(30, *FULL_RUNS), required=True)
    parser.add_argument("--compact-validators", action="store_true")
    parser.add_argument("--resident-index", action="store_true", help="require a resident live index")
    parser.add_argument("--cold-restart", action="store_true")
    parser.add_argument("--diagnostics", action="store_true", help="report short windows and five-minute latency trends")
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    if args.diagnostics and args.seconds != LONG_SECONDS:
        parser.error("--diagnostics requires --seconds 1800")
    if args.seconds == LONG_SECONDS:
        status = json.loads((args.directory / "run-status.json").read_text())
        require(status == {"outcome": "passed"}, "incomplete benchmark")
    result = check(args.directory, args.seconds, args.compact_validators, args.cold_restart,
                   include_diagnostics=args.diagnostics, resident_index=args.resident_index)
    check_index_publication(args.directory, args.resident_index)
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
