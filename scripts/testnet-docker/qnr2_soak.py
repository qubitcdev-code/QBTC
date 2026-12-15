#!/usr/bin/env python3
"""Guard and check a fresh single-host QNR2 endurance run."""

import argparse
import base64
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import subprocess
import tempfile
import time

from check_qnr2_live import Ledger, resources, rows, summary
from qnr2_live import docker, require


DAY = 86400
SMOKE = 90
GIB = 1 << 30
SUBNET = "172.29.199.0/24"


def schedule(seconds):
    require(seconds in (DAY, SMOKE), "unsupported soak profile")
    return ([3600, 25200, 46800, 68400], 90) if seconds == DAY else ([25], 12)


def check_free(work_free, docker_free, minimum=3):
    require(min(work_free, docker_free) >= minimum * GIB, "disk reserve violated")


def check_duration(seconds, host, driver_ms):
    require(seconds * 1000 <= driver_ms <= (seconds + 180) * 1000, "driver duration mismatch")
    require(driver_ms / 1000 <= host <= seconds + 600, "host duration mismatch")


def check_receipts(samples, seconds, duration_ms):
    previous = None
    confirmed = 0
    for receipt in samples:
        sent = receipt["SentMS"]
        inclusion = receipt["InclusionMS"]
        confirmation = receipt["ConfirmationMS"]
        require(confirmed <= sent <= seconds * 1000 and sent <= confirmed + 180000,
                "submission outside workload or overlapping confirmations")
        require(0 <= inclusion <= confirmation <= 180000, "bad latency")
        if seconds == DAY and previous is not None:
            require(sent - previous >= 29999, "invalid day cadence")
        previous = sent
        confirmed = sent + confirmation
    require(samples and confirmed <= duration_ms <= confirmed + 180000, "incomplete traffic")


def replay(directory, ledger, report, seconds, duration_ms):
    # The driver can leave multiple empty blocks between submissions.
    # Use the exact signing checkpoint, not the eventual inclusion height.
    samples = list(rows(directory / "transactions.jsonl"))
    check_receipts(samples, seconds, duration_ms)
    votes, heights, entitlements = {}, set(), {}
    height = last = index = 0
    for height, item in enumerate(rows(directory / "blocks.jsonl"), 1):
        b = item["Block"]
        header = b["header"]
        require(header["chain_id"] == ledger.chain and int(header["height"]) == height, "history gap")
        flags = [s["block_id_flag"] for s in b["last_commit"]["signatures"] or []]
        require((not flags if height == 1 else len(flags) == 4 and flags.count(2) >= 3),
                "invalid embedded votes")
        votes[height - 1] = flags
        txs = b["data"]["txs"] or []
        require(len(txs) <= 1, "unexpected batch")
        fee = 0
        if txs:
            require(index < len(samples), "missing receipt")
            receipt = samples[index]
            index += 1
            signed = receipt["SignedAfter"]
            kind = "claim" if index % 5 == 0 else "transfer"
            raw = base64.b64decode(txs[0], validate=True)
            require(last < signed < height and (seconds == DAY or not last or signed == last + 1)
                    and receipt["Height"] == height and receipt["Kind"] == kind
                    and receipt["Hash"] == sha256(raw).hexdigest(), "receipt mismatch")
            target = entitlements[signed][ledger.claims % 4] if kind == "claim" else None
            fee = ledger.transaction(raw, index, target)
            last = height
            heights.add(height)
        ledger.advance(header["time"], flags, fee)
        entitlements[height] = [a + b for a, b in zip(ledger.subsidies, ledger.fees)]
    require(report["height"] == height and index == len(samples), "truncated history or extra receipts")
    require(index >= seconds // 60, "insufficient transaction coverage")
    ledger.check(report)
    return votes, heights, {field: summary([s[field] for s in samples])
                            for field in ("InclusionMS", "ConfirmationMS")}


def check_restarts(events, slots, votes, heights, seconds):
    cuts, minimum = schedule(seconds)
    require([e["kind"] for e in events] == ["stop", "offline", "start", "recovered"] * len(cuts),
            "missing restart events")
    results = []
    for node, offset in enumerate(cuts):
        stop, offline, start, recovered = events[4*node:4*node+4]
        require(all(e["node"] == node for e in (stop, offline, start, recovered)), "wrong restart order")
        require(stop["elapsed"] <= offline["elapsed"] < start["elapsed"] <= recovered["elapsed"]
                and recovered["elapsed"] - start["elapsed"] <= 605, "invalid restart timestamps")
        require(offset <= stop["elapsed"] <= offset + 30, "restart outside schedule")
        require(minimum <= start["elapsed"] - offline["elapsed"] <= minimum + 45, "invalid downtime")
        before = stop["heights"]
        require(len(before) == 5 and min(before) > 0 and max(before)-min(before) <= 3,
                "node behind before restart")
        down, up = offline["heights"], start["heights"]
        require(len(down) == len(up) == 5 and down[node] == up[node] == 0 and
                down[4] >= before[4] and up[4] > down[4], "no progress while offline")
        first, last = down[4] + 1, up[4]
        current = recovered["heights"]
        require(len(current) == 5 and min(current) > 0 and max(current) - min(current) <= 2 and current[4] >= last,
                "failed catch-up")
        slot = slots[node]
        absent = {h for h in range(first, last+1) if votes[h][slot] == 1}
        bound = events[4*node+4]["heights"][4] if node+1 < len(cuts) else max(votes)
        resumed = next((h for h in range(last+1, bound+1) if votes[h][slot] == 2), None)
        require(absent and resumed, "missing signed absence or return")
        # The observer must have committed the successor while the validator
        # was still stopped. The last observed block alone proves inclusion.
        confirmed = {h for h in absent & heights if h < last}
        if seconds == DAY:
            require(confirmed, "no confirmed transaction in outage")
        results.append(dict(node=node, slot=slot, absent=len(absent), resumed=resumed,
                            offline_transactions=len(confirmed),
                            catchup_seconds=round(recovered["elapsed"]-start["elapsed"], 3)))
    return results


def soak_resources(samples):
    # Docker rotates its bounded log files. Use the peak retained size as
    # the monotonic counter expected by the live CPU and memory summarizer.
    peaks = [0] * 5
    measurements = []
    for row in samples:
        check_free(row["work_free"], row["docker_free"])
        retained = row["retained_log_bytes"]
        require(len(row["rss_kib"]) == len(row["heights"]) == len(retained) == 5 and
                min(retained) >= 0 and min(row["heights"]) > 0 and row["home_bytes"] > 0 and
                row["evidence_bytes"] > 0, "incomplete resource observations")
        peaks = list(map(max, peaks, retained))
        measurements.append(dict(row, log_bytes=peaks))
    output = resources(measurements)
    for i, item in enumerate(output):
        first, last = (s["retained_log_bytes"][i] for s in (samples[0], samples[-1]))
        del item["log_bytes"]
        item["retained_log_bytes"] = dict(first=first, last=last, growth=last-first, peak=peaks[i])
    return output


def verify(directory, seconds):
    schedule(seconds)
    report = json.loads((directory / "report.json").read_text())
    manifest = (directory / "manifest.bin").read_bytes()
    ledger = Ledger(manifest)
    events = list(rows(directory / "events.jsonl"))
    require(all(a["elapsed"] <= b["elapsed"] for a, b in zip(events, events[1:])), "nonmonotonic events")
    samples = [e for e in events if e["kind"] == "stats"]
    milestones = [e for e in events if e["kind"] != "stats"]
    ready, finished = milestones[0], milestones[-6]
    require(ready["kind"] == "ready" and ready["duration"] == seconds and
            ready["manifest_sha256"] == sha256(manifest).hexdigest() and
            sorted(ready["validators"]) == sorted(ledger.keys), "wrong profile or genesis")
    require(finished["kind"] == "finished", "unfinished soak")
    duration = int((directory / "soak-duration-ms").read_text())
    check_duration(seconds, finished["elapsed"], duration)
    require(len(samples) >= max(2, seconds // 180) and samples[0]["elapsed"] <= 30 and
            samples[-1]["elapsed"] >= seconds and
            all(0 < b["elapsed"] - a["elapsed"] <= 900 for a, b in zip(samples, samples[1:])),
            "incomplete observation interval")
    metrics = soak_resources(samples)
    for i, row in enumerate(milestones[-5:]):
        require(row["kind"] == "replica" and row["node"] == i, "missing durable replica")
        m = re.fullmatch(r"durable=(\d+) verified=(\d+) root=([0-9a-f]{64})", row["result"])
        require(m and int(m[1]) >= int(m[2]) == report["height"] and m[3] == report["app_hash"],
                "durable root disagreement")
    votes, heights, latency = replay(directory, ledger, report, seconds, duration)
    slots = [ledger.keys.index(k) for k in ready["validators"]]
    restarts = check_restarts(milestones[1:-6], slots, votes, heights, seconds)
    return dict(profile="day" if seconds == DAY else "smoke", driver_ms=duration,
                host_seconds=finished["elapsed"], height=report["height"], app_hash=report["app_hash"],
                transfers=ledger.transfers, claims=ledger.claims, transfer_fee_atoms=str(ledger.charges),
                claim_fee_atoms=str(ledger.claims), balances=report["balances"],
                credited_fee_atoms=str(sum(ledger.fees)), burned_atoms=str(ledger.burned), latency=latency,
                min_free_bytes=min(min(e["work_free"], e["docker_free"]) for e in samples),
                peak_home_bytes=max(e["home_bytes"] for e in samples),
                peak_evidence_bytes=max(e["evidence_bytes"] for e in samples),
                restarts=restarts, resources=metrics)


def stop_cleanly(*names):
    docker("stop", "-t", 30, *names, timeout=180)
    require(docker("wait", *names).splitlines() == ["0"] * len(names), "unclean node shutdown")


def privileged(*args):
    prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
    return subprocess.check_output([*prefix, *args], timeout=20, text=True).split()


def retained_logs(paths):
    # json-file keeps the active log and at most one uncompressed sibling.
    # Restrict the lookup to the five Docker-provided log directories.
    parents = [str(Path(path).parent) for path in paths]
    files = privileged("find", *parents, "-maxdepth", "1", "-type", "f",
                       "-name", "*-json.log*", "-printf", "%p %s\n")
    sizes = {path: int(size) for path, size in zip(files[::2], files[1::2])}
    require(len(paths) == 5 and all(path in sizes for path in paths), "missing Docker logs")
    return [sizes[path] + sizes.get(path + ".1", 0) for path in paths]


def healthy_heights(read, stopped=None):
    for attempt in range(3):
        current = read()
        if len(current) == 5 and all((h == 0 if i == stopped else h > 0) for i, h in enumerate(current)):
            return current
        if attempt < 2:
            time.sleep(1)
    raise RuntimeError("unhealthy height sample")


def write_status(directory, status, **fields):
    pending = directory / ".heartbeat.tmp"
    pending.write_text(json.dumps(dict(status=status, time=time.time(), **fields)) + "\n")
    pending.replace(directory / "heartbeat.json")


class Guard:
    def __init__(self, evidence, docker_root):
        self.evidence = evidence
        self.docker_root = docker_root
        self.progress = {}

    def space(self, minimum=3):
        available = shutil.disk_usage(self.evidence).free
        docker_free = int(privileged("df", "-B1", "--output=avail", "--", self.docker_root)[-1])
        check_free(available, docker_free, minimum)
        return dict(work_free=available, docker_free=docker_free)

    def tick(self, elapsed, phase):
        state = self.space()
        for name in ("blocks.jsonl", "transactions.jsonl"):
            path = self.evidence / name
            size = path.stat().st_size if path.exists() else 0
            old, changed = self.progress.get(name, (0, 0))
            require(size >= old, f"truncated {name}")
            if size > old:
                changed = elapsed
            require(elapsed - changed <= 240, f"stalled {name}")
            self.progress[name] = (size, changed)
            state[name] = size
        write_status(self.evidence, phase, elapsed=elapsed, **state)
        return state


def run(args, work):
    cuts, downtime = schedule(args.seconds)
    evidence = args.evidence.resolve()
    root = work / "homes"
    wallet = root / "coordinator"
    guard = Guard(evidence, docker("info", "--format", "{{.DockerRootDir}}"))
    guard.space(12 if args.seconds == DAY else 4)
    tag = "qnr2-soak-" + secrets.token_hex(10)
    subnet = SUBNET.split("/")[0].rsplit(".", 1)[0]
    context = work / "image"
    context.mkdir()
    for name in ("node", "load"):
        shutil.copyfile(getattr(args, name), context / name)
        (context / name).chmod(0o755)
    (context / "Dockerfile").write_text("FROM scratch\nCOPY node load /\n")
    common = ["--read-only", "--user", f"{os.getuid()}:{os.getgid()}", "--pull=never",
              "--log-driver=json-file", "--log-opt=max-size=32m", "--log-opt=max-file=2"]
    output = ["-v", f"{evidence}:/out"]
    nodes = []
    managed = []
    network = None
    born = time.monotonic()

    def elapsed():
        return time.monotonic() - born

    def event(kind, **fields):
        row = dict(time=time.time(), elapsed=elapsed(), kind=kind, **fields)
        with (evidence / "events.jsonl").open("a") as stream:
            print(json.dumps(row), file=stream)
        if kind not in ("stats", "ready"):
            print(json.dumps(row), flush=True)

    def launch(name, *options, bridge=tag):
        # Replay uses a private disk-backed scratch directory, not guest RAM.
        tmp = work / (name + "-tmp")
        tmp.mkdir()
        managed.append(name)
        docker("run", "-d", *common, "--network", bridge, "--name", name,
               "-v", f"{tmp}:/tmp", *options)

    def heights():
        h = json.loads(docker("exec", nodes[4], "/load", "status", SUBNET))
        require(len(h) == 5, "missing height sample")
        return h

    def sample():
        space = guard.tick(elapsed(), "running")
        stats = docker("stats", "--no-stream", "--format", "{{.Name}} {{.CPUPerc}} {{.MemUsage}}",
                       *nodes).splitlines()
        paths = docker("inspect", "--format", "{{.LogPath}}", *nodes).splitlines()
        require(len(paths) == 5 and all(paths), "missing Docker logs")
        logs = retained_logs(paths)
        pids = docker("inspect", "--format", "{{.State.Pid}}", *nodes).splitlines()
        require(len(pids) == 5 and all(int(pid) > 0 for pid in pids), "missing node PID")
        rss = [int(next(line for line in Path(f"/proc/{pid}/status").read_text().splitlines()
                        if line.startswith("VmRSS:")).split()[1]) for pid in pids]
        # LevelDB can remove obsolete files between enumeration and stat.
        for attempt in range(3):
            try:
                sizes = subprocess.check_output(["du", "-s", "-B1", root, evidence],
                                                timeout=60, text=True).splitlines()
                break
            except subprocess.CalledProcessError:
                if attempt == 2:
                    raise
        home, public = (int(s.split()[0]) for s in sizes)
        row = dict(usage=stats, retained_log_bytes=logs, heights=healthy_heights(heights), rss_kib=rss,
                   home_bytes=home, evidence_bytes=public, **space)
        # The shared summarizer requires two samples. Validate the first one
        # immediately, before continuing a potentially day-long workload.
        soak_resources([row, row])
        event("stats", **row)

    def restart(i):
        before = healthy_heights(heights)
        require(min(before) > 0 and max(before)-min(before) <= 3, "node behind before restart")
        event("stop", node=i, heights=before)
        stop_cleanly(nodes[i])
        down = healthy_heights(heights, i)
        require(down[4] >= before[4], "observer height regressed")
        event("offline", node=i, heights=down)
        until = elapsed() + downtime
        while elapsed() < until:
            guard.tick(elapsed(), "offline")
            time.sleep(max(0, min(10, until - elapsed())))
        after = healthy_heights(heights, i)
        require(after[4] > down[4], "no observed outage progress")
        docker("start", nodes[i])
        event("start", node=i, heights=after)
        deadline = elapsed() + 600
        while elapsed() < deadline:
            guard.tick(elapsed(), "catching-up")
            current = heights()
            if min(current) > 0 and max(current)-min(current) <= 2:
                event("recovered", node=i, heights=current)
                return
            time.sleep(2)
        raise RuntimeError("validator catch-up timeout")

    def verify_offline(*extra):
        name = f"{tag}-check-{len(managed)}"
        guard.space()
        launch(name, *output, *extra, bridge="none")
        deadline = elapsed() + 1800
        while docker("inspect", "-f", "{{.State.Running}}", name) == "true":
            require(elapsed() < deadline, "verification timeout")
            write_status(evidence, "verifying", elapsed=elapsed(), **guard.space())
            time.sleep(2)
        result = docker("logs", name)
        require(docker("wait", name) == "0", "offline verification failed")
        return result

    docker("build", "--network=none", "-t", tag, context)
    try:
        network = docker("network", "create", "--internal", "--subnet", SUBNET, tag)
        docker("run", "--rm", *common, "--network=none", "-v", f"{work}:/work",
               "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777", tag, "/node", "init",
               "--experimental", "--root", "/work/homes")
        manifest = wallet / "manifest.bin"
        shutil.copyfile(manifest, evidence / "manifest.bin")
        fingerprint = sha256(manifest.read_bytes()).hexdigest()
        validators = [json.loads((root / f"node{i}" / "qnr2.json").read_text())["Validator"]
                      for i in range(4)]
        for i in range(5):
            name = f"{tag}-{i}"
            launch(name, "--ip", f"{subnet}.{10+i}", "-v", f"{root}/node{i}:/home", tag, "/node",
                   "start", "--experimental", "--soak", "--home", "/home", "--docker-subnet", SUBNET)
            nodes.append(name)
        while min(heights()) < 2:
            require(elapsed() <= 180, "initial synchronization timeout")
            time.sleep(2)
        driver = tag + "-load"
        born = time.monotonic()
        event("ready", duration=args.seconds, validators=validators, manifest_sha256=fingerprint, tag=tag)
        print(f"Starting {tag}, pinned manifest SHA-256 {fingerprint}", flush=True)
        launch(driver, *output, "-v", f"{wallet}:/keys:ro", tag, "/load", "soak",
               "/out", "/keys", SUBNET, f"{args.seconds}s")
        next_sample = 0
        index = 0
        while docker("inspect", "-f", "{{.State.Running}}", driver) == "true":
            now = elapsed()
            require(now < args.seconds + 600, "workload timeout")
            guard.tick(now, "running")
            if index < len(cuts) and now >= cuts[index]:
                restart(index)
                index += 1
            if now >= next_sample:
                sample()
                next_sample = now + (120 if args.seconds == DAY else 20)
            time.sleep(5 if args.seconds == DAY else 1)
        if docker("wait", driver) != "0":
            print(docker("logs", "--tail", 5, driver), flush=True)
            raise RuntimeError("workload failed")
        require(index == len(cuts), "missing restart")
        sample()
        event("finished", heights=heights())
        stop_cleanly(*nodes)
        write_status(evidence, "verifying", elapsed=elapsed())
        verify_offline(tag, "/load", "verify", "/out")
        for i in range(5):
            result = verify_offline("-v", f"{root}/node{i}/data:/data", tag, "/load", "replica",
                                    "/out", "/data/qnr2.db")
            event("replica", node=i, result=result)
        return verify(evidence, args.seconds)
    finally:
        # Resource names are fresh per run. Never prune shared Docker objects.
        errors = []
        for name in reversed(managed):
            try:
                if docker("inspect", "-f", "{{.State.Running}}", name) == "true":
                    docker("stop", "-t", 30, name)
                docker("rm", name)
            except subprocess.SubprocessError:
                errors.append(name)
        if network:
            docker("network", "rm", network)
        docker("image", "rm", tag)
        require(not errors, f"cleanup incomplete: {errors}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ("node", "load", "evidence", "verify"):
        parser.add_argument("--" + option, type=Path)
    parser.add_argument("--seconds", type=int, choices=(SMOKE, DAY), default=DAY)
    args = parser.parse_args()
    if args.verify:
        print(json.dumps(verify(args.verify, args.seconds), sort_keys=True, indent=2))
        return
    if not all((args.node, args.load, args.evidence)):
        parser.error("supply --node, --load and --evidence or use --verify")
    os.umask(0o077)
    args.evidence.mkdir(mode=0o700)

    def terminate(sig, frame):
        raise InterruptedError("termination requested")

    signal.signal(signal.SIGTERM, terminate)
    try:
        write_status(args.evidence, "starting")
        with tempfile.TemporaryDirectory(dir=args.evidence.resolve().parent, prefix=".soak-") as tmp:
            result = run(args, Path(tmp))
        (args.evidence / "summary.json").write_text(json.dumps(result, indent=2, sort_keys=True) + "\n")
        write_status(args.evidence, "passed", profile=result["profile"], height=result["height"])
    except BaseException as exc:
        write_status(args.evidence, "failed", error=type(exc).__name__)
        raise


if __name__ == "__main__":
    main()
