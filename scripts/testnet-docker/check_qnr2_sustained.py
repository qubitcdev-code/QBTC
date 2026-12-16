#!/usr/bin/env python3
"""Reconcile sustained QNR2 receipts after signed verify-sustain replay."""

import argparse
from bisect import bisect_left
import json
from pathlib import Path

from check_qnr2_concurrent import reconcile, timings, transaction
from check_qnr2_live import digest, require, rows


RATE = 110
LANES = 1024
SECONDS = 300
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
    require(seconds in (30, SECONDS), "unexpected sustained duration")
    require(len(receipts) == RATE * seconds, "incomplete workload")
    require(all(r["Status"] == "admitted" and r["SentUS"] < seconds * MICROS for r in receipts),
            "unacknowledged or late offer")
    width = min(60, seconds)
    intervals = []
    for start in range(0, seconds, width):
        end = start + width
        sent, included, confirmed = (sum(start * MICROS <= r[field] < end * MICROS for r in receipts)
                                     for field in ("SentUS", "IncludedUS", "ConfirmedUS"))
        outstanding = sum(r["SentUS"] < end * MICROS <= r["ConfirmedUS"] for r in receipts)
        intervals.append(dict(start=start, end=end, sent=sent, included=included, confirmed=confirmed,
                              confirmed_tps=round(confirmed / width, 3), outstanding=outstanding))
        if seconds == SECONDS:
            require(confirmed >= TARGET * width, f"only {confirmed} confirmations in [{start}, {end})")
    if seconds == SECONDS:
        require(len(receipts) * MICROS >= TARGET * elapsed, "throughput below target with drain")
    return intervals


def slowest_minute(receipts, seconds):
    """Find the exact minimum for [s, s + 60s) on the microsecond clock."""
    width = 60 * MICROS
    last = seconds * MICROS - width
    require(last >= 0, "need a full minute")
    times = sorted(r["ConfirmedUS"] for r in receipts)
    # Moving forward can only reduce the count when confirmations leave
    # the left edge. Crossing the right edge can only add confirmations.
    candidates = {0} | {t + 1 for t in times if 0 <= t < last}
    count, start = min((bisect_left(times, s + width) - bisect_left(times, s), s)
                       for s in candidates)
    return dict(start_us=start, end_us=start + width, confirmed=count,
                confirmed_tps=round(count / 60, 3))


def check_inventory(directory, result):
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
    return checked


def check_cold(directory, result):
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
    require(type(elapsed) is int and 0 < elapsed <= 600 * 10**9 and
            all(type(h) is int and h >= target for h in heights) and
            max(heights) - min(heights) <= 2, "missing cold progress")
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


def check(directory, seconds, compact=False, cold=False):
    require(not cold or compact, "cold recovery requires compact validators")
    events = directory / "events.jsonl"
    if events.exists():
        ready = next(rows(events), {})
        require(ready.get("kind") == "ready" and ready.get("compact_validators", False) is compact and
                ready.get("cold_restart", False) is cold, "storage profile mismatch")
    bench = json.loads((directory / "benchmark.json").read_text())
    require(type(bench["rate"]) is int and bench["rate"] == RATE and
            type(bench["seconds"]) is int and bench["seconds"] == seconds, "wrong sustained profile")
    receipts = list(rows(directory / "transactions.jsonl"))
    elapsed = bench["elapsed_us"]
    result = timings(receipts, RATE, seconds, elapsed)
    intervals = windows(receipts, seconds, elapsed)
    result.update(windows=intervals, profile="sustained" if seconds == SECONDS else "smoke",
                  sustained_100_tps=(seconds == SECONDS), lanes=LANES)
    result = reconcile(directory, receipts, LANES, Lanes().spend, result)
    if seconds == SECONDS:
        result["slowest_minute"] = slowest_minute(receipts, seconds)
    if compact:
        require(seconds == SECONDS, "compact storage needs a full sustained run")
        result["stores"] = check_inventory(directory, result)
        if cold:
            result["cold"] = check_cold(directory, result)
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--seconds", type=int, choices=(30, SECONDS), required=True)
    parser.add_argument("--compact-validators", action="store_true")
    parser.add_argument("--cold-restart", action="store_true")
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    print(json.dumps(check(args.directory, args.seconds, args.compact_validators, args.cold_restart), indent=2))
