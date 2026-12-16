#!/usr/bin/env python3
"""Run and independently check a local compact-validator rehearsal."""

import argparse
from hashlib import sha256
import json
import os
import re
from pathlib import Path
import shutil
import tempfile
import time

from check_qnr2_live import check, rows
from qnr2_live import docker, require, run

SECONDS = 900
CUTS = (400, 465, 530, 595)
DOWNTIMES = (20, 20, 20, 240)
REQUIRED_STORES = {"cs.wal", "qnr2.db", "blockstore.db", "state.db"}


def sealed(root, index):
    directory = root / f"node{index}" / "data" / "cs.wal"
    sizes, hashes = {}, {}
    for p in directory.glob("wal.[0-9]*"):
        sizes[p.name] = p.stat().st_size
        digest = sha256()
        with p.open("rb") as stream:
            for chunk in iter(lambda: stream.read(1 << 20), b""):
                digest.update(chunk)
        hashes[p.name] = digest.hexdigest()
    return sizes, hashes


def validate_tail(stop):
    before, after = stop["before"], stop["after"]
    old, new = stop["before_sha256"], stop["after_sha256"]
    require(old.keys() == before.keys() and new.keys() == after.keys() and
            all(re.fullmatch("[0-9a-f]{64}", value) for value in (*old.values(), *new.values())),
            "missing WAL digest")
    require(all(old[key] == new[key] for key in old.keys() & new.keys()), "modified WAL tail")
    return reclaimed(before, after)


def reclaimed(before, after):
    for snapshot in (before, after):
        require(snapshot and all(re.fullmatch(r"wal\.[0-9]{3,}", key) and type(n) is int and n > 0
                                 for key, n in snapshot.items()), "invalid WAL inventory")
        indices = sorted(int(name[4:]) for name in snapshot)
        require(all(n == indices[0] + i and f"wal.{n:03d}" in snapshot for i, n in enumerate(indices)),
                "non-contiguous or noncanonical WAL inventory")
    numbers = sorted(before, key=lambda name: int(name[4:]))
    require(len(numbers) >= 2 and numbers[-1] in after, "missing recovery tail")
    removed = [name for name in numbers if name not in after]
    require(removed and removed == numbers[:len(removed)], "no sealed prefix removed")
    require(all(before[name] == after[name] for name in before.keys() & after.keys()), "modified sealed file")
    return sum(before[name] for name in removed)


def validate_store(store, signed, archive):
    first, tip = store["base"], store["tip"]
    require(type(first) is int and type(tip) is int and 1 <= first <= tip <= 100000,
            "invalid inventory bounds")
    require(type(store["bytes"]) is dict and all(type(size) is int and size >= 0
                                                for size in store["bytes"].values()), "invalid store allocation")
    count = tip - first + 1
    require(tip >= len(signed) >= first >= 1 and len(store["hashes"]) == count, "wrong retained heights")
    require(all(store["bytes"].get(name, 0) > 0 for name in REQUIRED_STORES),
            "missing store allocation")
    if archive:
        require(first == 1 and store["bytes"].get("tx_index.db", 0) > 0, "incomplete observer archive")
    else:
        require(first > 1 and first % 16 == 1 and 64 <= count <= 79, "wrong pruning boundary")
        require("tx_index.db" not in store["bytes"], "unexpected validator index")
    require(store["hashes"][:len(signed)-first+1] == signed[first-1:], "block hash mismatch")
    return dict(base=first, tip=tip, count=count, bytes=store["bytes"])


def check_overlap(stores):
    # Signed evidence stops at H+1. Compare all later overlapping local
    # blocks as well, even if some engines stopped a few heights earlier.
    seen = {}
    for store in stores:
        for height, value in enumerate(store["hashes"], store["base"]):
            require(type(value) is str and re.fullmatch("[0-9a-f]{64}", value), "invalid local block hash")
            require(seen.setdefault(height, value) == value, "local block hash disagreement")


def allocation(path, active):
    sizes = {}
    for item in path.iterdir():
        total = 0
        for entry in item.rglob("*") if item.is_dir() else (item,):
            try:
                if entry.is_file():
                    total += entry.stat().st_blocks * 512
            except FileNotFoundError:
                # Compaction can rotate a file during online sampling.
                if not active:
                    raise
        sizes[item.name] = total
    return sizes


def storage_growth(events, stores):
    samples = [e["stores"] for e in events if e["kind"] == "stats"]
    require(samples and all(len(s) == 5 for s in samples), "missing disk samples")
    for i, store in enumerate(stores):
        first = samples[0][i]
        require(all(all(type(n) is int and n >= 0 for n in s[i].values()) for s in samples),
                "bad disk allocation")
        require(all(REQUIRED_STORES <= s[i].keys() for s in samples), "incomplete disk sample")
        require(all(("tx_index.db" in s[i]) == (i == 4) for s in samples), "unexpected live index")
        store["initial_bytes"] = first
        store["growth_bytes"] = {k: v - first.get(k, 0) for k, v in store["bytes"].items()}
        store["peak_sampled_bytes"] = max(sum(s[i].values()) for s in samples)


class Capture:
    def __init__(self, evidence):
        self.evidence = evidence
        self.stops = []

    def sample(self, root):
        return [allocation(root / f"node{i}" / "data", active=True) for i in range(5)]

    def offline(self, root, index, heights):
        down = heights()
        require(down[index] == 0 and down[4] > 0, "failed to stop")
        before, digests = sealed(root, index)
        start = time.monotonic()
        time.sleep(DOWNTIMES[index])
        self.stops.append(dict(before=before, before_sha256=digests, offline=down,
                               downtime_seconds=time.monotonic()-start))

    def recovered(self, root, index):
        stop = self.stops[index]
        stop["after"], stop["after_sha256"] = sealed(root, index)
        print(f"Validator {index} WAL inventory: {self.stops[index]}", flush=True)

    def inspect(self, root, tag, common):
        stores = []
        for index in range(5):
            path = root / f"node{index}" / "data"
            row = json.loads(docker("run", "--rm", *common, "--network=none", "-v", f"{path}:/data:ro",
                                    tag, "/load", "history", "/data"))
            row["bytes"] = allocation(path, active=False)
            stores.append(row)
        data = dict(stops=self.stops, stores=stores)
        (self.evidence / "history.json").write_text(json.dumps(data, indent=2) + "\n")


def verify(directory):
    metrics = check(directory, SECONDS, CUTS, DOWNTIMES)
    history = json.loads((directory / "history.json").read_text())
    decisions = list(rows(directory / "blocks.jsonl"))
    signed = [block["Commit"]["block_id"]["hash"].lower() for block in decisions]
    successor = json.loads((directory / "node4.json").read_text())
    require(int(successor["Commit"]["height"]) == len(signed) + 1, "wrong successor height")
    signed.append(successor["Commit"]["block_id"]["hash"].lower())
    require(len(history["stores"]) == 5 and len(history["stops"]) == 4, "missing storage measurements")
    metrics["stores"] = [validate_store(store, signed, i == 4) for i, store in enumerate(history["stores"])]
    check_overlap(history["stores"])
    events = list(rows(directory / "events.jsonl"))
    storage_growth(events, metrics["stores"])
    replicas = [e for e in events if e["kind"] == "replica"]
    for measurement, replica in zip(metrics["stores"], replicas):
        require(replica["result"].startswith(f"durable={measurement['tip']} "), "store heights disagree")
    stops = [e for e in events if e["kind"] == "stop"]
    starts = [e for e in events if e["kind"] == "start"]
    recovered = [e for e in events if e["kind"] == "recovered"]
    payments = {s["Height"] for s in rows(directory / "transactions.jsonl") if s["Kind"] == "transfer"}
    for i, stop in enumerate(history["stops"]):
        restart = metrics["restarts"][i]
        restart["wal_reclaimed_bytes"] = validate_tail(stop)
        require(DOWNTIMES[i] <= stop["downtime_seconds"] <= starts[i]["time"] - stops[i]["time"] + 1,
                "wrong stopped duration")
        low, high = stop["offline"][4], starts[i]["heights"][4]
        require(stop["offline"][i] == 0 and stops[i]["heights"][4] <= low < high < len(signed), "invalid offline range")
        restart["offline_progress"] = high - low
        if i == 3:
            require(high - low > 79, "last outage did not exceed the full block window")
        # The commit at H is in the successor at H+1, indexed by H here.
        require(any(low < h < high and
                    decisions[h]["Block"]["last_commit"]["signatures"][restart["slot"]]["block_id_flag"] == 1
                    for h in payments), "missing confirmed transfer with validator absent")
        end = stops[i+1]["heights"][4] if i < 3 else len(signed)
        require(any(recovered[i]["heights"][4] < h < end for h in payments), "no payment after catch-up")
    return metrics


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for flag in ("node", "load", "evidence", "verify"):
        parser.add_argument("--" + flag, type=Path)
    args = parser.parse_args()
    if args.verify:
        print(json.dumps(verify(args.verify), indent=2))
        return
    if not all((args.node, args.load, args.evidence)):
        parser.error("supply --node, --load and --evidence or use --verify")
    os.umask(0o077)
    args.seconds, args.cuts = SECONDS, CUTS
    args.evidence.mkdir(mode=0o700)
    parent = args.evidence.resolve().parent
    require(shutil.disk_usage(parent).free >= 4 << 30, "need 4 GiB free")
    with tempfile.TemporaryDirectory(dir=parent, prefix=".compact-") as temp:
        run(args, Path(temp), Capture(args.evidence))
    metrics = verify(args.evidence)
    (args.evidence / "summary.json").write_text(json.dumps(metrics, indent=2) + "\n")


if __name__ == "__main__":
    main()
