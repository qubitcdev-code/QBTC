#!/usr/bin/env python3
"""Reconcile sustained QNR2 receipts after signed verify-sustain replay."""

import argparse
import base64
from bisect import bisect_left, bisect_right
from hashlib import sha256
from itertools import islice
import json
import math
from pathlib import Path
import re
from typing import NamedTuple

from check_qnr2_concurrent import reconcile, timings, transaction
from check_qnr2_live import digest, require, resources, summary, timestamp


RATE = 110
LANES = 1024
SECONDS = 300
LONG_SECONDS = 1800
TWO_HOURS = 7200
LONG_RUNS = (LONG_SECONDS, TWO_HOURS)
FULL_RUNS = (SECONDS, *LONG_RUNS)
LONG_COLD_LIMIT = 1800
START_FREE = 24 << 30
START_MEMORY = 2 << 30
RESERVE_FREE = 3 << 30
RESERVE_MEMORY = 512 << 20
TARGET = 100
MICROS = 1_000_000


class Budget(NamedTuple):
    start_free: int
    reserve_free: int
    start_memory: int
    reserve_memory: int
    audit_seconds: int
    offline_seconds: int
    cold_seconds: int


# Storage and memory in bytes. These timeouts never extend the offer window.
BUDGETS = {
    LONG_SECONDS: Budget(START_FREE, RESERVE_FREE, START_MEMORY, RESERVE_MEMORY, 900, 1800, LONG_COLD_LIMIT),
    TWO_HOURS: Budget(80 << 30, 6 << 30, 4 << 30, 1 << 30, 3600, 7200, 7200),
}


def two_hour_files(directory, pin):
    """Check the external anchor and bound file sizes before parsing."""
    require(isinstance(pin, str) and re.fullmatch("[0-9a-f]{64}", pin), "invalid external manifest pin")
    limit = 16 << 20
    for name, maximum in (
            ("manifest.bin", 44 + 4 * 1992 + 4 + LANES * 57),
            ("started", 128), ("benchmark.json", 1024), ("report.json", 1 << 20),
            ("compact.json", limit), ("cold.json", limit), ("events.jsonl", 64 << 20),
            ("blocks.jsonl", 12 << 30), ("transactions.jsonl", 1024 * RATE * TWO_HOURS)):
        path = directory / name
        require(path.is_file() and 0 < path.stat().st_size <= maximum, f"invalid size for {name}")
    manifest = (directory / "manifest.bin").read_bytes()
    offset = 44 + 4 * 1992
    require(len(manifest) == offset + 4 + LANES * 57 and manifest[:4] == b"QNR2" and
            int.from_bytes(manifest[offset:offset + 4], "little") == LANES and
            sha256(manifest).hexdigest() == pin, "wrong manifest pin or grant count")
    for name in ("benchmark.json", "compact.json", "cold.json"):
        json.loads((directory / name).read_text(), object_pairs_hook=unique)
    report = json.loads((directory / "report.json").read_text(), object_pairs_hook=unique)
    require(all(re.fullmatch("[0-9a-f]{64}", report[key]) for key in ("app_hash", "results_hash", "successor")),
            "missing execution commitment")
    for i in range(5):
        path = directory / f"node{i}.json"
        require(path.is_file() and 0 < path.stat().st_size <= limit, "missing signed successor")
        item = json.loads(path.read_text(), object_pairs_hook=unique)
        header, commit = item["Block"]["header"], item["Commit"]
        require(int(header["height"]) == int(commit["height"]) == report["height"] + 1 and
                header["chain_id"] == report["chain"] and not item["Block"]["data"]["txs"] and
                commit["block_id"]["hash"].lower() == report["successor"] and
                header["app_hash"].lower() == report["app_hash"] and
                header["last_results_hash"].lower() == report["results_hash"], "wrong signed successor")
    # Slots contain the voting public key, power and payout owner.
    return {manifest[start:start + 1952].hex() for start in range(44, offset, 1992)}


def unique(pairs):
    obj = dict(pairs)
    require(len(obj) == len(pairs), "duplicate JSON field")
    return obj


def bounded_rows(path, limit=16 << 20):
    with path.open("rb") as stream:
        while line := stream.readline(limit + 1):
            require(len(line) <= limit and line.endswith(b"\n"), "oversized or truncated record")
            yield json.loads(line, object_pairs_hook=unique)


def two_hour_receipts(path):
    # Reuse a fixed set of field names across 792,000 independent JSON objects.
    fields = ("Index", "Hash", "Fee", "SentUS", "AckUS", "Status", "Height", "IncludedUS", "ConfirmedUS")
    for row in bounded_rows(path, 1024):
        require(type(row) is dict and len(row) == len(fields) and all(k in row for k in fields) and
                row["Status"] == "admitted" and re.fullmatch("[0-9a-f]{64}", row["Hash"]),
                "invalid two-hour receipt")
        yield {k: row[k] for k in fields}


def guest_io(samples, active, start):
    """The guest's work disk and PSI also include unrelated guest activity."""
    device = samples[0]["io"]["device"]
    require(isinstance(device, str) and device, "missing work disk")
    keys = ("read_sectors", "written_sectors", "some_us", "full_us")
    previous = dict.fromkeys(keys, 0)
    for row in samples:
        data = row["io"]
        require(data["device"] == device and
                all(type(data[k]) is int and data[k] >= previous[k] for k in keys) and
                data["full_us"] <= data["some_us"], "invalid guest I/O counters")
        previous = data

    def interval(group):
        require(len(group) >= 2, "missing guest I/O samples")
        a, b = group[0], group[-1]
        span = b["elapsed"] - a["elapsed"]
        require(span > 0, "invalid guest I/O interval")
        delta = {key: b["io"][key] - a["io"][key] for key in keys}
        return dict(first_seconds=a["elapsed"] - start, last_seconds=b["elapsed"] - start,
                    samples=len(group), read_bytes=512 * delta["read_sectors"],
                    written_bytes=512 * delta["written_sectors"], some_us=delta["some_us"],
                    full_us=delta["full_us"], full_pct=round(delta["full_us"] / (span * MICROS) * 100, 3))

    windows = []
    for offset in range(0, TWO_HOURS, 300):
        group = [e for e in active if start + offset <= e["elapsed"] < start + offset + 300]
        windows.append(dict(start=offset, end=offset + 300, **interval(group)))
    return dict(device=device, total=interval(active), windows=windows)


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


def diagnostics(receipts, seconds=LONG_SECONDS):
    """Describe batching and latency drift after all acceptance checks."""
    times = sorted(row["ConfirmedUS"] for row in receipts)
    intervals = []
    for span in (1, 5, 10, 15, 30, 60):
        edges = [bisect_left(times, t * MICROS) for t in range(0, seconds + 1, span)]
        counts = [end - start for start, end in zip(edges, edges[1:])]
        intervals.append(dict(seconds=span, rolling_minimum=slowest_window(times, seconds, span),
                              aligned=len(counts), empty=counts.count(0),
                              below_target=sum(n < span * TARGET for n in counts)))
    latency = []
    for start in range(0, seconds, 300):
        end = start + 300
        batch = [r for r in receipts if start * MICROS <= r["ConfirmedUS"] < end * MICROS]
        # Each accepted minute contains at least 6,000 confirmations.
        latency.append(dict(start=start, end=end, confirmed=len(batch),
                            ack_ms=summary([(r["AckUS"] - r["SentUS"]) / 1000 for r in batch]),
                            inclusion_ms=summary([(r["IncludedUS"] - r["SentUS"]) / 1000 for r in batch]),
                            successor_ms=summary([(r["ConfirmedUS"] - r["IncludedUS"]) / 1000 for r in batch]),
                            confirmation_ms=summary([(r["ConfirmedUS"] - r["SentUS"]) / 1000 for r in batch])))
    return dict(windows=intervals, latency=latency,
                confirmed_in_drain=len(times) - bisect_left(times, seconds * MICROS))


def performance(receipts, seconds, elapsed):
    result = timings(receipts, RATE, seconds, elapsed)
    intervals = windows(receipts, seconds, elapsed)
    full = seconds in FULL_RUNS
    result.update(windows=intervals, profile="sustained" if full else "smoke",
                  sustained_100_tps=full, lanes=LANES)
    if full:
        result["slowest_minute"] = slowest_minute(receipts, seconds)
    if seconds in LONG_RUNS:
        require(result["slowest_minute"]["confirmed"] >= TARGET * 60, "rolling minute below target")
        confirmed = sorted(row["ConfirmedUS"] for row in receipts)
        sent = sorted(row["SentUS"] for row in receipts)
        # Group completions and sends observed on the same microsecond.
        result["peak_unconfirmed"] = max(n - bisect_right(confirmed, t) for n, t in enumerate(sent, 1))
        if seconds == TWO_HOURS:
            acks = sorted(row["AckUS"] for row in receipts)
            result["peak_rpc_overlap"] = max(n - bisect_right(acks, t) for n, t in enumerate(sent, 1))
            require(result["peak_rpc_overlap"] <= 32, "RPC overlap exceeds the worker limit")
    return result


def check_resource_samples(samples, names, limits):
    for e in samples:
        for key in ("data_bytes", "rss_kib", "heights", "log_bytes"):
            values = e[key]
            require(len(values) == 5 and all(type(v) is int and v >= 0 for v in values),
                    "invalid resource observations")
        require(type(e["free_bytes"]) is int and e["free_bytes"] >= limits["min_free_bytes"] and
                min(e["data_bytes"]) > 0 and sorted(v.split()[0] for v in e["usage"]) == sorted(names),
                "incomplete node sample")
        if "min_available_bytes" in limits:
            require(type(e["available_bytes"]) is int and e["available_bytes"] >= limits["min_available_bytes"],
                    "incomplete node sample")
    resources(samples)


def sample_interval(events, steps, elapsed, started, seconds):
    ready, load, finished = steps[:3]
    limits = steps[-1]
    require(all(type(e["elapsed"]) in (float, int) and math.isfinite(e["elapsed"]) for e in events) and
            all(a["elapsed"] <= b["elapsed"] for a, b in zip(events, events[1:])), "nonmonotonic observations")
    require(ready["time"] <= started <= load["time"] <= started + 5, "inconsistent load start")
    observed = finished["elapsed"] - load["elapsed"]
    # The driver starts before the controller notices its marker. Translate
    # that one local offset once. All subsequent boundaries use monotonic time.
    start = load["elapsed"] - (load["time"] - started)
    end = start + seconds
    host = finished["elapsed"] - start
    require(abs(finished["observed_seconds"] - observed) <= 1 and
            elapsed / MICROS - 1 <= host <= elapsed / MICROS + 120, "inconsistent host interval")
    samples = [e for e in events if e["kind"] == "stats"]
    running = samples[1:-1]
    active = [e for e in running if start <= e["elapsed"] < end]
    require(len(active) >= seconds // 10 and samples[0]["phase"] == "before" and samples[-1]["phase"] == "after" and
            ready["elapsed"] <= samples[0]["elapsed"] <= start <= load["elapsed"] <= running[0]["elapsed"] and
            running[-1]["elapsed"] <= samples[-1]["elapsed"] <= finished["elapsed"] and
            all(e["phase"] == "running" for e in running), "incomplete resource samples")
    require(active[0]["elapsed"] - start <= 45 and end - active[-1]["elapsed"] <= 45 and
            all(0 < b["elapsed"] - a["elapsed"] <= 45 for a, b in zip(running, running[1:])), "sampling gap")
    check_resource_samples(samples, ready["nodes"], limits)
    return samples, active, start, host


def short_observations(events, pin, elapsed, started):
    """The five-minute audit records disk reserves, including checks between live samples."""
    steps = [e for e in events if e["kind"] != "stats"]
    require([e["kind"] for e in steps] ==
            ["ready", "load", "finished"] + ["replica"] * 5 + ["cold_replica"] * 5 + ["limits"] and
            events[-1]["kind"] == "limits", "incomplete five-minute resource evidence")
    ready, load, limits = steps[0], steps[1], steps[-1]
    require(ready["manifest_sha256"] == pin and ready["policy"] == load["policy"] == "fifo" and
            all(type(x) is int for x in (ready["rate"], load["rate"], ready["duration"], load["seconds"])) and
            ready["rate"] == load["rate"] == RATE and ready["duration"] == load["seconds"] == SECONDS,
            "wrong five-minute resource profile")
    low = limits["min_free_bytes"]
    require(type(low) is type(ready["free_bytes"]) is int and ready["free_bytes"] >= 12 << 30 and
            RESERVE_FREE <= low <= ready["free_bytes"] and "min_available_bytes" not in limits,
            "inadequate resource reserve")
    require(len(ready["nodes"]) == len(set(ready["nodes"])) == 5, "incomplete resource samples")
    _, active, _, host = sample_interval(events, steps, elapsed, started, SECONDS)
    return dict(samples=len(active), min_free_bytes=low, observed_seconds=host)


def check_observations(events, elapsed, pin, started, seconds=LONG_SECONDS, *, validators=None):
    """Cross-check one continuous host timeline independently of the driver."""
    budget = BUDGETS[seconds]
    steps = [e for e in events if e["kind"] != "stats"]
    require([e["kind"] for e in steps] ==
            ["ready", "load", "finished", "shutdown"] + ["replica"] * 5 +
            ["cold_start", "cold_stopped"] + ["cold_replica"] * 5 + ["limits"], "incomplete long run")
    ready, load, finished, stopped = steps[:4]
    limits = steps[-1]
    if seconds == TWO_HOURS or ready.get("trim_observer_wal") is True:
        require(all(type(x) is int for x in (ready["duration"], ready["rate"], load["seconds"], load["rate"])),
                "invalid long run profile")
    if seconds == TWO_HOURS:
        # Node directory order is independent of canonical voting order.
        reported = ready.get("validators")
        require(type(reported) is list and len(reported) == 4 and all(type(key) is str for key in reported)
                and len(set(reported)) == 4 and set(reported) == validators, "wrong ready validator set")
    require(ready["duration"] == load["seconds"] == seconds and ready["manifest_sha256"] == pin and
            ready["policy"] == load["policy"] == "fifo" and ready["rate"] == load["rate"] == RATE and
            all(re.fullmatch("[0-9a-f]{64}", ready[key]) for key in ("node_sha256", "load_sha256")),
            "wrong long run profile")
    for event in (ready, finished):
        heights = event["heights"]
        require(len(heights) == 5 and all(type(h) is int and h >= 2 for h in heights)
                and max(heights) - min(heights) <= 2, "inconsistent node heights")
    require(min(finished["heights"]) > max(ready["heights"]), "missing node progress")
    names = ready["nodes"]
    require(len(names) == len(set(names)) == 5 and names == stopped["nodes"] ==
            steps[9]["nodes"] == steps[10]["nodes"], "changed cold restart group")
    for key, initial, reserve in (("free_bytes", budget.start_free, budget.reserve_free),
                                  ("available_bytes", budget.start_memory, budget.reserve_memory)):
        low = limits["min_" + key]
        require(type(low) is type(ready[key]) is int and ready[key] >= initial and reserve <= low <= ready[key],
                "inadequate resource reserve")
    samples, active, start, host = sample_interval(events, steps, elapsed, started, seconds)
    result = dict(samples=len(active), min_free_bytes=limits["min_free_bytes"],
                  min_available_bytes=limits["min_available_bytes"], observed_seconds=host)
    if seconds == TWO_HOURS:
        result["guest_io"] = guest_io(samples, active, start)
    return result


def check_archive(item, summary, expected, first_hash):
    proof = item.get("tx_search")
    require(type(proof) is dict and type(proof.get("count")) is int and proof["count"] > 0 and
            proof == expected and item["hashes"][0] == first_hash, "wrong observer search or first block")
    summary.update(tx_search=proof, first_block_hash=first_hash)


def check_inventory(directory, result, *, long_run=False, block_rows=bounded_rows, trim_observer_wal=False):
    from qnr2_retention import check_overlap, validate_store
    stores = json.loads((directory / "compact.json").read_text(), object_pairs_hook=unique)
    events = list(bounded_rows(directory / "events.jsonl"))
    replicas = [e for e in events if e["kind"] == "replica"]
    require(events[0]["kind"] == "ready" and events[0]["compact_validators"] is True and
            len(stores) == len(replicas) == 5, "incomplete compact profile")
    signed, search, transfers = [], sha256(), 0
    for h, item in enumerate(block_rows(directory / "blocks.jsonl"), 1):
        signed.append(item["Commit"]["block_id"]["hash"].lower())
        if trim_observer_wal:
            # Reproduce observer-history from the signed bodies, in block order.
            for i, tx in enumerate(item["Block"]["data"]["txs"] or []):
                search.update(h.to_bytes(8, "big") + i.to_bytes(4, "big"))
                search.update(sha256(base64.b64decode(tx, validate=True)).digest())
                transfers += 1
    next_block = json.loads((directory / "node4.json").read_text(), object_pairs_hook=unique)["Commit"]
    require(len(signed) == result["height"] and int(next_block["height"]) == len(signed)+1,
            "wrong inventory checkpoint")
    signed.append(next_block["block_id"]["hash"].lower())
    checked = []
    for i, (item, event) in enumerate(zip(stores, replicas)):
        store = validate_store(item, signed, i == 4)
        if trim_observer_wal and i == 4:
            require(transfers == result["confirmed"], "wrong observer search count")
            check_archive(item, store, dict(count=transfers, sha256=search.hexdigest()), signed[0])
        else:
            require("tx_search" not in item, "unexpected observer search")
        require(type(event["node"]) is int and event["node"] == i and event["result"] ==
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


def check_cold(directory, result, timeout=600, *, two_hours=False, trim_observer_wal=False):
    from qnr2_retention import check_overlap, validate_store, validate_tail

    previous = json.loads((directory / "compact.json").read_text(), object_pairs_hook=unique)
    record = json.loads((directory / "cold.json").read_text(), object_pairs_hook=unique)
    stores, tails, heights = record["stores"], record["tails"], record["heights"]
    events = list(bounded_rows(directory / "events.jsonl"))
    replicas = [e for e in events if e["kind"] == "cold_replica"]
    elapsed = record["elapsed_ns"]
    require(events[0].get("cold_restart") is True and
            events[0].get("trim_observer_wal", False) is trim_observer_wal and
            len(tails) == (5 if trim_observer_wal else 4) and
            len(stores) == len(replicas) == len(heights) == 5, "incomplete cold inventory")
    target = max(s["tip"] for s in previous) + 3
    require(type(elapsed) is int and 0 < elapsed <= timeout * 10**9 and
            all(type(h) is int and h >= target for h in heights) and
            max(heights) - min(heights) <= 2, "missing cold progress")
    if timeout in {b.cold_seconds for b in BUDGETS.values()}:
        start, stop = [e for e in events if e["kind"] in ("cold_start", "cold_stopped")]
        require(start["target"] == target and stop["heights"] == heights and stop["elapsed_ns"] == elapsed
                and stop["elapsed"] - start["elapsed"] >= elapsed / 10**9, "inconsistent cold observations")
    # The original archive includes signed H+1. In a long recovery a
    # validator can already have pruned every pre-restart height. First
    # verify the observer's entire old prefix, then require an unbroken
    # intersection with its new history. Later heights are local evidence.
    anchor = previous[4]["hashes"]
    if two_hours:
        validate_store(stores[4], anchor, True)
    summary = []
    for i, (item, event) in enumerate(zip(stores, replicas)):
        reference = anchor
        if two_hours and i < 4:
            require(type(item["tip"]) is int and item["tip"] >= len(anchor), "invalid cold tip")
            reference = stores[4]["hashes"][:item["tip"]]
        store = validate_store(item, reference, i == 4)
        require(store["tip"] >= heights[i] and type(event["node"]) is int and event["node"] == i and event["result"] ==
                f"durable={store['tip']} verified={result['height']} root={result['app_hash']}",
                "wrong reopened ledger")
        if i == 4 and trim_observer_wal:
            original = result["stores"][4]
            check_archive(item, store, original["tx_search"], original["first_block_hash"])
        else:
            require("tx_search" not in item, "unexpected observer search")
        if i < 4 or trim_observer_wal:
            if trim_observer_wal:
                require(type(tails[i].get("node")) is int and tails[i]["node"] == i, "wrong WAL inventory node")
            removed = validate_tail(tails[i])
            if trim_observer_wal:
                # CometBFT v0.40.1 rotates heads at 10 MiB. Reject short,
                # artificially split WAL fixtures in a sustained rehearsal.
                require(all(n >= 10 << 20 for key in ("before", "after") for n in tails[i][key].values()),
                        "missing natural WAL rotation")
                if i == 4:
                    receipt = tails[i].get("startup")
                    count = len(tails[i]["before"].keys() - tails[i]["after"].keys())
                    require(type(receipt) is dict and all(type(v) is int for v in receipt.values()) and
                            receipt == {"height": previous[i]["tip"], "segments": count},
                            "wrong observer WAL startup receipt")
                    store["startup_segments_removed"] = count
                else:
                    require("startup" not in tails[i], "unexpected observer WAL startup receipt")
            before = previous[i]["bytes"]["cs.wal"]
            after = store["bytes"]["cs.wal"]
            require(removed <= sum(tails[i]["before"].values()) <= before and
                    sum(tails[i]["after"].values()) <= after < before, "invalid WAL reduction")
            store.update(sealed_bytes_removed=removed, wal_bytes_saved=before-after)
            if trim_observer_wal:
                # Include both stopped inventories in the published summary,
                # including hashes of the prefix absent after the restart.
                encoded = json.dumps(tails[i], sort_keys=True, separators=(",", ":")).encode("ascii")
                store["wal_inventory_sha256"] = sha256(encoded).hexdigest()
        summary.append(store)
    check_overlap(previous + stores)
    return dict(elapsed_ns=elapsed, heights=heights, stores=summary)


def check_index_profile(events, bench, resident_index, cold, report=None, *, packed_journal=False,
                        trim_observer_wal=False):
    """The live driver records its actual index. The controller checks each reopened store."""
    require(bench.get("resident_index", False) is resident_index, "wrong live replay index")
    require("packed_journal" not in bench, "the live replay requires a plain journal")
    require("trim_observer_wal" not in bench, "unexpected observer WAL option on the live driver")
    selected = [e for e in events if e["kind"] in ("ready", "load", "replica", "cold_replica")]
    require(all(e.get("resident_index", False) is resident_index for e in selected), "wrong replica index profile")
    require(all(e.get("packed_journal", False) is packed_journal for e in selected), "wrong replica journal profile")
    require(all(e.get("trim_observer_wal", False) is trim_observer_wal for e in selected),
            "wrong observer WAL profile")
    if resident_index or packed_journal or trim_observer_wal:
        replicas = ["replica"] * 5 + (["cold_replica"] * 5 if cold else [])
        require([e["kind"] for e in selected] == ["ready", "load", *replicas] and
                all(type(e["node"]) is int and e["node"] == i % 5 for i, e in enumerate(selected[2:])),
                "incomplete replica storage observations")
        for event in selected[2:]:
            match = re.fullmatch(r"durable=(\d+) verified=(\d+) root=([0-9a-f]{64})", event.get("result", ""))
            require(match and int(match[1]) >= int(match[2]) == report["height"] and match[3] == report["app_hash"],
                    "wrong replica checkpoint")


def check_index_publication(directory, resident_index, *, packed_journal=False, trim_observer_wal=False,
                            result=None, manifest_pin=None):
    if trim_observer_wal:
        require(result is not None and result.get("trim_observer_wal") is True and
                result.get("resident_index", False) is resident_index and
                result.get("packed_journal", False) is packed_journal, "wrong publication profile")
        return check_publication(directory, manifest_pin, result, seconds=result.get("window_seconds"))
    for name in ("summary.json", "resources.json"):
        path = directory / name
        if resident_index or packed_journal or path.exists():
            require(path.is_file() and 0 < path.stat().st_size <= 16 << 20, f"missing or oversized {name}")
            publication = json.loads(path.read_text(), object_pairs_hook=unique)
            require(publication.get("resident_index", False) is resident_index, f"wrong index profile in {name}")
            require(publication.get("packed_journal", False) is packed_journal, f"wrong journal profile in {name}")
            require(publication.get("trim_observer_wal", False) is trim_observer_wal,
                    f"wrong observer WAL profile in {name}")


def check_charges(seconds, result):
    expected = RATE * seconds // 3 * (8 + 16 + 32)
    require(result["fees"] == expected == result["credits"] + result["burned"], "wrong total charges")


def check(directory, seconds, compact=False, cold=False, *, include_diagnostics=False, manifest_pin=None,
          resident_index=False, packed_journal=False, trim_observer_wal=False):
    require(not cold or compact, "cold recovery requires compact validators")
    require(not trim_observer_wal or cold, "observer WAL trimming requires cold recovery")
    require(not include_diagnostics or seconds in LONG_RUNS, "diagnostics require the long run")
    events = directory / "events.jsonl"
    require(seconds in (30, *FULL_RUNS), "unexpected sustained duration")
    if seconds in LONG_RUNS:
        require(compact and cold and events.is_file() and (directory / "collected").is_file()
                and (directory / "started").is_file(),
                "long run requires compact validators and cold recovery evidence")
    validators = None
    if seconds == TWO_HOURS:
        validators = two_hour_files(directory, manifest_pin)
    else:
        require(manifest_pin is None, "unexpected manifest pin for this profile")
    timeline = list(bounded_rows(events)) if events.exists() else []
    if events.exists():
        ready = timeline[0] if timeline else {}
        require(ready.get("kind") == "ready" and ready.get("compact_validators", False) is compact and
                ready.get("cold_restart", False) is cold, "storage profile mismatch")
    bench = json.loads((directory / "benchmark.json").read_text(), object_pairs_hook=unique)
    report = json.loads((directory / "report.json").read_text(), object_pairs_hook=unique)
    check_index_profile(timeline, bench, resident_index, cold, report, packed_journal=packed_journal,
                        trim_observer_wal=trim_observer_wal)
    require(type(bench["rate"]) is int and bench["rate"] == RATE and
            type(bench["seconds"]) is int and bench["seconds"] == seconds, "wrong sustained profile")
    # Reject extra records without reading an unbounded receipt stream.
    # The much larger signed block archive is streamed by reconcile and check_inventory.
    read_receipts = two_hour_receipts if seconds == TWO_HOURS else bounded_rows
    receipts = list(islice(read_receipts(directory / "transactions.jsonl"), RATE * seconds + 1))
    elapsed = bench["elapsed_us"]
    result = performance(receipts, seconds, elapsed)
    if resident_index:
        result["resident_index"] = True
    if packed_journal:
        result["packed_journal"] = True
    if trim_observer_wal:
        result["trim_observer_wal"] = True
    if seconds in LONG_RUNS:
        pin = manifest_pin if seconds == TWO_HOURS else sha256((directory / "manifest.bin").read_bytes()).hexdigest()
        started = timestamp((directory / "started").read_text().strip())
        result["observations"] = check_observations(timeline, elapsed, pin, started, seconds,
                                                    validators=validators)
    elif trim_observer_wal:
        pin = sha256((directory / "manifest.bin").read_bytes()).hexdigest()
        started = timestamp((directory / "started").read_text().strip())
        result["observations"] = short_observations(timeline, pin, elapsed, started)
    result = reconcile(directory, receipts, LANES, Lanes().spend, result, block_rows=bounded_rows)
    if seconds in LONG_RUNS:
        check_charges(seconds, result)
        result.update(balances=report["balances"], live_atoms=report["live"], subsidies=report["subsidies"],
                      credited_atoms_by_slot=report["fees"])
    if compact:
        require(seconds in FULL_RUNS, "compact storage needs a full sustained run")
        result["stores"] = check_inventory(directory, result, long_run=seconds in LONG_RUNS,
                                           trim_observer_wal=trim_observer_wal)
        if cold:
            timeout = BUDGETS[seconds].cold_seconds if seconds in LONG_RUNS else 600
            result["cold"] = check_cold(directory, result, timeout, two_hours=seconds == TWO_HOURS,
                                        trim_observer_wal=trim_observer_wal)
    if include_diagnostics:
        result["diagnostics"] = diagnostics(receipts, seconds)
    return result


def check_publication(directory, pin, result, *, seconds=TWO_HOURS):
    """Reproduce both publications from replay, samples and the final reserve observations."""
    from qnr2_concurrent import summarize

    def matches(name, expected):
        path = directory / name
        require(path.is_file() and 0 < path.stat().st_size <= 16 << 20, f"missing or oversized {name}")
        recorded = json.loads(path.read_text(), object_pairs_hook=unique)
        if result.get("trim_observer_wal") is True:
            # Numeric equality alone accepts booleans and floating-point byte counts.
            return json.dumps(recorded, sort_keys=True, allow_nan=False) == json.dumps(
                expected, sort_keys=True, allow_nan=False)
        return recorded == expected

    require(matches("summary.json", {k: v for k, v in result.items() if k != "diagnostics"}),
            "changed run summary")
    require(type(seconds) is int and seconds in FULL_RUNS, "wrong publication duration")
    if seconds == TWO_HOURS:
        require(isinstance(pin, str) and re.fullmatch("[0-9a-f]{64}", pin), "invalid external manifest pin")
    else:
        require(pin is None, "unexpected external manifest pin")
        pin = sha256((directory / "manifest.bin").read_bytes()).hexdigest()
    samples = [e for e in bounded_rows(directory / "events.jsonl") if e["kind"] == "stats"]
    profile = {key: True for key in ("resident_index", "packed_journal", "trim_observer_wal") if result.get(key) is True}
    expected = dict(rate=RATE, seconds=seconds, policy="fifo", manifest_sha256=pin,
                    height=result["height"], app_hash=result["app_hash"], resources=summarize(samples),
                    min_free_bytes=result["observations"]["min_free_bytes"], **profile)
    if seconds in LONG_RUNS:
        expected["min_available_bytes"] = result["observations"]["min_available_bytes"]
    require(matches("resources.json", expected), "changed resource report")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--seconds", type=int, choices=(30, *FULL_RUNS), required=True)
    parser.add_argument("--manifest-pin", help="external manifest SHA-256, required for 7200 seconds")
    parser.add_argument("--compact-validators", action="store_true")
    parser.add_argument("--resident-index", action="store_true", help="require a resident live index")
    parser.add_argument("--packed-journal", action="store_true", help="require packed journals on all five replicas")
    parser.add_argument("--cold-restart", action="store_true")
    parser.add_argument("--trim-observer-wal", action="store_true",
                        help="require observer WAL reclamation and complete transaction search evidence")
    parser.add_argument("--diagnostics", action="store_true", help="report short windows and five-minute latency trends")
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    if args.trim_observer_wal and not args.cold_restart:
        parser.error("--trim-observer-wal requires --cold-restart")
    if args.diagnostics and args.seconds not in LONG_RUNS:
        parser.error("--diagnostics requires --seconds 1800 or 7200")
    if args.seconds == TWO_HOURS and args.manifest_pin is None:
        parser.error("--seconds 7200 requires --manifest-pin")
    if args.seconds != TWO_HOURS and args.manifest_pin is not None:
        parser.error("--manifest-pin requires --seconds 7200")
    if args.seconds in LONG_RUNS:
        marker = args.directory / "run-status.json"
        require(marker.stat().st_size <= 1024, "oversized status")
        status = json.loads(marker.read_text(), object_pairs_hook=unique)
        require(status == {"outcome": "passed"}, "incomplete benchmark")
    result = check(args.directory, args.seconds, args.compact_validators, args.cold_restart,
                   include_diagnostics=args.diagnostics, manifest_pin=args.manifest_pin,
                   resident_index=args.resident_index, packed_journal=args.packed_journal,
                   trim_observer_wal=args.trim_observer_wal)
    check_index_publication(args.directory, args.resident_index, packed_journal=args.packed_journal,
                            trim_observer_wal=args.trim_observer_wal, result=result, manifest_pin=args.manifest_pin)
    if args.seconds == TWO_HOURS and not args.trim_observer_wal:
        check_publication(args.directory, args.manifest_pin, result)
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
