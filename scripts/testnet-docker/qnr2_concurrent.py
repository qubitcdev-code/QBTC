#!/usr/bin/env python3
"""Run one concurrent QNR2 rate on a fresh local Docker network."""

import argparse
from functools import partial
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tempfile
import time

from check_qnr2_live import resources
from check_qnr2_concurrent import check
from qnr2_live import docker, require


SUBNET = "172.29.198.0/24"
LONG_SECONDS = 1800
TWO_HOURS = 7200
LONG_RUNS = (LONG_SECONDS, TWO_HOURS)


def digest(path):
    with path.open("rb") as data:
        return sha256(data.read()).hexdigest()


def allocated(path):
    """Count allocated blocks, tolerating concurrent LevelDB compaction."""
    size = 0
    for entry in path.iterdir():
        try:
            if entry.is_dir():
                size += allocated(entry)
            else:
                size += entry.stat().st_blocks * 512
        except FileNotFoundError:
            continue
    return size


def healthy(heights):
    return len(heights) == 5 and min(heights) >= 2 and max(heights) - min(heights) <= 2


def heights(nodes):
    return json.loads(docker("exec", nodes[4], "/load", "status", SUBNET, timeout=30))


def wait_ready(nodes):
    deadline = time.monotonic() + 90
    while time.monotonic() < deadline:
        current = heights(nodes)
        if healthy(current):
            return current
        time.sleep(1)
    raise RuntimeError("expected five healthy QNR2 replicas")


def measure(nodes, homes):
    usage = docker("stats", "--no-stream", "--format", "{{.Name}} {{.CPUPerc}} {{.MemUsage}}", *nodes)
    inspected = docker("inspect", "--format", "{{.State.Pid}} {{.LogPath}}", *nodes).splitlines()
    require(len(inspected) == 5 and len(usage.splitlines()) == 5, "missing node statistics")
    paths, rss = [], []
    for line in inspected:
        pid, path = line.split(maxsplit=1)
        require(int(pid) > 0 and path.startswith("/"), "missing process or log")
        status = Path(f"/proc/{pid}/status").read_text().splitlines()
        rss.append(int(next(line for line in status if line.startswith("VmRSS:")).split()[1]))
        paths.append(path)
    prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
    sizes = subprocess.check_output([*prefix, "stat", "-c", "%s", "--", *paths], text=True, timeout=10)
    data = [allocated(home / "data") for home in homes]
    return dict(heights=heights(nodes), usage=usage.splitlines(), rss_kib=rss,
                log_bytes=list(map(int, sizes.split())), data_bytes=data)


def summarize(samples):
    output = resources(samples)
    for i, node in enumerate(output):
        sizes = [s["data_bytes"][i] for s in samples]
        node["data_bytes"] = {"first": sizes[0], "last": sizes[-1],
                              "growth": sizes[-1] - sizes[0], "max": max(sizes)}
    return output


def check_replica(result, report):
    match = re.fullmatch(r"durable=(\d+) verified=(\d+) root=([0-9a-f]{64})", result)
    require(match and int(match[1]) >= int(match[2]) == report["height"] and match[3] == report["app_hash"],
            "wrong durable checkpoint")


def check_replay(evidence, pin, output):
    from check_qnr2_sustained import unique

    # The live driver had a writable evidence mount. Only the original
    # coordinator digest, held by this process, is an independent anchor.
    require(digest(evidence / "manifest.bin") == pin, "changed evidence manifest")
    with (evidence / "events.jsonl").open() as rows:
        ready = json.loads(next(rows), object_pairs_hook=unique)
    require(ready["kind"] == "ready" and ready["manifest_sha256"] == pin, "wrong recorded manifest pin")
    lines = output.splitlines()
    require(len(lines) == 2 and lines[0] == f"manifest_sha256={pin}", "wrong replay manifest pin")
    require(lines[1] == (evidence / "report.json").read_text(), "wrong replay report")


def check_space(work, docker_root, minimum=3):
    prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
    free = subprocess.check_output([*prefix, "df", "-B1", "--output=avail", "--", docker_root],
                                   text=True, timeout=10).split()[-1]
    value = min(shutil.disk_usage(work).free, int(free))
    require(value >= minimum << 30, f"need {minimum} GiB free")
    return value


def check_storage(work, docker_root):
    prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
    filesystems = subprocess.check_output([*prefix, "stat", "-f", "-c", "%T", "--", work, docker_root],
                                          text=True, timeout=10).splitlines()
    require(len(filesystems) == 2 and all(fs not in ("ramfs", "tmpfs") for fs in filesystems),
            "long run needs disk-backed work and Docker storage")


def check_memory(minimum):
    for line in Path("/proc/meminfo").read_text().splitlines():
        if line.startswith("MemAvailable:"):
            _, value, units = line.split()
            available = int(value) * 1024
            require(units == "kB" and available >= minimum, "guest memory reserve violated")
            return available
    raise RuntimeError("missing guest memory observation")


def work_disk(work):
    dev = work.stat().st_dev
    path = (Path("/sys/dev/block") / f"{os.major(dev)}:{os.minor(dev)}").resolve(strict=True)
    return path.parent.name if (path / "partition").is_file() else path.name


def sample_io(device):
    """Linux reports 512-byte sectors and cumulative PSI stall microseconds."""
    entries = [s.split() for s in Path("/proc/diskstats").read_text().splitlines()]
    disks = [entry for entry in entries if len(entry) >= 10 and entry[2] == device]
    require(len(disks) == 1, "missing or ambiguous guest work disk")
    fields = Path("/proc/pressure/io").read_text().splitlines()
    pressure = {s.split()[0]: int(s.split("total=")[1]) for s in fields}
    require("some" in pressure and "full" in pressure, "missing guest I/O pressure")
    return dict(device=device, read_sectors=int(disks[0][5]), written_sectors=int(disks[0][9]),
                some_us=pressure["some"], full_us=pressure["full"])


def completed_logs(handle, deadline, reserve):
    # Only called after a successful exit. Read the same immutable log
    # from the beginning on retry, without rerunning the container.
    require(time.monotonic() < deadline, "offline replay timeout")
    try:
        return docker("logs", handle, timeout=15)
    except subprocess.TimeoutExpired:
        reserve()
        require(time.monotonic() < deadline, "offline replay timeout")
        return docker("logs", handle, timeout=15)


def stop_group(nodes, long_run):
    if long_run:
        docker("stop", "-t", 45, *nodes, timeout=270)
    else:
        docker("stop", "-t", 20, *nodes)


def restart_compact(nodes, homes, inventory, evidence, reserve, audit, event=None, seconds=LONG_SECONDS,
                    *, trim_observer_wal=False):
    from qnr2_retention import sealed
    from check_qnr2_sustained import BUDGETS
    timeout = BUDGETS[seconds].cold_seconds if event else 600
    tails = []
    for i in range(5 if trim_observer_wal else 4):
        reserve()
        sizes, digests = sealed(homes[i].parent, i)
        tails.append(dict(before=sizes, before_sha256=digests))
        if trim_observer_wal:
            tails[-1]["node"] = i
    target = max(s["tip"] for s in inventory) + 3
    reserve()
    if event:
        event("cold_start", nodes=nodes, target=target)
    start = time.monotonic_ns()
    docker("start", *nodes)
    while True:
        reserve()
        current = heights(nodes)
        elapsed = time.monotonic_ns() - start
        require(elapsed <= timeout * 10**9, "cold recovery timeout")
        if healthy(current) and min(current) >= target:
            break
        time.sleep(1)
    stop_group(nodes, event is not None)
    require(docker("wait", *nodes, timeout=30).splitlines() == ["0"] * 5, "unclean cold shutdown")
    if event:
        event("cold_stopped", nodes=nodes, heights=current, elapsed_ns=elapsed)
    if trim_observer_wal:
        # Only the observer writes this line to stdout. Count only a completed
        # cleanup under the home lock, before the engine can rotate its WAL.
        since = docker("inspect", "--format", "{{.State.StartedAt}}", nodes[4], timeout=15)
        require(re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z", since), "missing observer start time")
        marker = docker("logs", "--since", since, nodes[4], timeout=30)
        match = re.fullmatch(r"qnr2-observer-wal height=([1-9][0-9]{0,5}) segments=([1-9][0-9]{0,5})", marker)
        require(match and int(match[1]) == inventory[4]["tip"], "missing observer WAL startup receipt")
        tails[4]["startup"] = dict(height=int(match[1]), segments=int(match[2]))
    for i, stop in enumerate(tails):
        reserve()
        stop["after"], stop["after_sha256"] = sealed(homes[i].parent, i)
    stores = [audit(i, "cold_replica") for i in range(5)]
    record = dict(tails=tails, stores=stores, elapsed_ns=elapsed, heights=current)
    (evidence / "cold.json").write_text(json.dumps(record, indent=2) + "\n")


def run(args, work):
    sustained = getattr(args, "sustain", False)
    resident = getattr(args, "resident_index", False)
    packed = getattr(args, "packed_journal", False)
    require(not resident or sustained, "resident index requires a sustained workload")
    require(not packed or sustained, "packed journals require a sustained workload")
    profile = {"resident_index": True} if resident else {}
    if packed:
        profile["packed_journal"] = True
    compact = getattr(args, "compact_validators", False)
    cold = getattr(args, "cold_restart", False)
    trim = getattr(args, "trim_observer_wal", False)
    require(not trim or cold, "observer WAL trimming requires cold recovery")
    if trim:
        profile["trim_observer_wal"] = True
    long_run = args.seconds in LONG_RUNS
    two_hours = args.seconds == TWO_HOURS
    require(not cold or compact, "cold recovery requires compact validators")
    if long_run:
        require(sustained and compact and cold and args.policy == "fifo" and args.rate == 110,
                "long run requires FIFO, compact validators and cold recovery")
    if compact:
        require(sustained and args.seconds in (300, *LONG_RUNS), "compact storage needs a full sustained run")
        from qnr2_retention import allocation
    free_bytes, available = [], []

    def reserve(minimum=3):
        if long_run:
            available.append(check_memory(budget.reserve_memory if available else budget.start_memory))
            minimum = max(minimum, budget.reserve_free >> 30)
        free_bytes.append(check_space(work, docker_root, minimum))
        return free_bytes[-1]

    decode = json.loads
    if sustained:
        from check_qnr2_sustained import check as sustained_check, LANES, BUDGETS, unique
        # Reject ambiguous objects before normalizing the offline history.
        decode = partial(json.loads, object_pairs_hook=unique)
        docker_root = docker("info", "--format", "{{.DockerRootDir}}")
        if long_run:
            budget = BUDGETS[args.seconds]
            check_storage(work, docker_root)
            reserve(budget.start_free >> 30)
            if two_hours:
                device = work_disk(work)
                sample_io(device)
        else:
            reserve(12 if args.seconds == 300 else 4)

    tag = "qnr2-rate-" + secrets.token_hex(8)
    evidence = args.evidence.resolve()
    image = work / "image"
    image.mkdir()
    for name in ("node", "load"):
        shutil.copyfile(getattr(args, name), image / name)
        (image / name).chmod(0o755)
    (image / "Dockerfile").write_text("FROM scratch\nCOPY node load /\n")
    label = "qbtc.qnr2.concurrent=" + tag
    common = ["--label", label, "--read-only", "--user", f"{os.getuid()}:{os.getgid()}", "--pull=never"]

    def scratch():
        if not sustained:
            return ["--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777"]
        path = tempfile.mkdtemp(dir=work)
        return ["-v", f"{path}:/tmp"]
    homes = [work / "homes" / f"node{i}" for i in range(5)]
    wallet = work / "homes" / "coordinator"
    nodes, samples = [], []
    network = None
    born = time.monotonic()

    def event(kind, **fields):
        row = dict(time=time.time(), elapsed=time.monotonic() - born, kind=kind, **fields)
        with (evidence / "events.jsonl").open("a") as out:
            print(json.dumps(row, allow_nan=False), file=out)
        if kind not in ("ready", "stats"):
            print(row, flush=True)

    def sample(phase):
        values = measure(nodes, homes)
        if sustained:
            values["free_bytes"] = reserve()
        if long_run:
            values["available_bytes"] = available[-1]
        if two_hours:
            values["io"] = sample_io(device)
        samples.append(values)
        event("stats", phase=phase, **values)

    def offline(*command):
        opts = [*common, *scratch(), "--network=none", "-v", f"{evidence}:/out:ro"]
        if not sustained:
            return docker("run", "--rm", *opts, *command, timeout=600)
        reserve()
        deadline = time.monotonic() + (budget.offline_seconds if long_run else 1800)
        handle = docker("run", "-d", *opts, *command)
        while docker("inspect", "-f", "{{.State.Running}}", handle, timeout=15) == "true":
            require(time.monotonic() < deadline, "offline replay timeout")
            reserve()
            time.sleep(2)
        require(docker("wait", handle, timeout=15) == "0", "offline replay failed")
        output = completed_logs(handle, deadline, reserve)
        require(time.monotonic() < deadline, "offline replay timeout")
        reserve()
        return output

    docker("build", "--network=none", "-t", tag, image)
    try:
        network = docker("network", "create", "--internal", "--subnet", SUBNET, tag)
        docker("run", "--rm", *common, *scratch(), "--network=none", "-v", f"{work}:/work",
               tag, "/node", "init", "--experimental", "--root", "/work/homes",
               *(["--compact-validators"] if compact else []),
               *(["--resident-index"] if resident else []),
               *(["--packed-journal"] if packed else []),
               "--bench-grants", LANES if sustained else args.rate * args.seconds)
        pin = digest(wallet / "manifest.bin")
        shutil.copyfile(wallet / "manifest.bin", evidence / "manifest.bin")
        require(digest(evidence / "manifest.bin") == pin, "wrong manifest copy")
        policy = ["--fair"] if args.policy == "fair" else []
        if sustained:
            policy = ["--throughput"]
        for i, home in enumerate(homes):
            name = f"{tag}-{i}"
            # Docker reuses this command on cold restart. The initial observer
            # has no WAL to reclaim. Never pass the option to validators.
            observer = ["--trim-observer-wal"] if trim and i == 4 else []
            docker("run", "-d", *common, *scratch(), "--network", tag, "--ip", f"172.29.198.{10+i}",
                   "--name", name, "--log-driver=json-file", "-v", f"{home}:/home", tag, "/node",
                   "start", "--experimental", "--home", "/home", "--docker-subnet", SUBNET, *policy, *observer)
            nodes.append(name)
        current = wait_ready(nodes)
        validators = [decode((home / "qnr2.json").read_text())["Validator"] for home in homes[:4]]
        preflight = dict(nodes=nodes, free_bytes=free_bytes[0]) if long_run or trim else {}
        if long_run:
            preflight["available_bytes"] = available[0]
        event("ready", heights=current, duration=args.seconds, rate=args.rate, policy=args.policy, **preflight,
              validators=validators, node_sha256=digest(image / "node"), load_sha256=digest(image / "load"),
              manifest_sha256=pin, compact_validators=compact, cold_restart=cold, **profile)
        print("Pinned manifest SHA-256", pin, flush=True)
        sample("before")
        driver = tag + "-load"
        mode = "sustain-resident" if resident else "sustain" if sustained else "bench"
        deadline = time.monotonic() + args.seconds + 360
        docker("run", "-d", *common, *scratch(), "--network", tag, "--name", driver, "-v", f"{evidence}:/out",
               "-v", f"{wallet}:/keys:ro", tag, "/load",
               mode, "/out", "/keys", SUBNET,
               *([] if sustained else [args.rate]), args.seconds)
        started = None

        def stop_nodes():
            require(started is not None and len(samples) > 1, "missing load interval")
            current = wait_ready(nodes)
            sample("after")
            event("finished", heights=current, observed_seconds=time.monotonic() - started)
            stop_group(nodes, long_run)

        stopped = False
        next_sample = 0
        while docker("inspect", "-f", "{{.State.Running}}", driver, timeout=15) == "true":
            now = time.monotonic()
            require(now < deadline, "benchmark timeout")
            if started is None and (evidence / "started").exists():
                started = now
                next_sample = now
                event("load", rate=args.rate, seconds=args.seconds, policy=args.policy, **profile)
            if sustained and not stopped and (evidence / "collected").exists():
                # Collection ends the RPC phase. The private ledger audit
                # replays the entire journal and has a separate deadline.
                if long_run:
                    deadline = now + budget.audit_seconds
                stop_nodes()
                stopped = True
            if now >= next_sample:
                if started is not None and not stopped:
                    sample("running")
                elif sustained:
                    reserve()
                next_sample = now + 3
            time.sleep(0.2)
        require(docker("wait", driver, timeout=15) == "0", "driver failed")
        require(time.monotonic() < deadline, "benchmark timeout")
        if long_run:
            require((evidence / "collected").is_file(), "missing signed successors")
        if not stopped:
            stop_nodes()
        if sustained:
            require(docker("wait", *nodes, timeout=30).splitlines() == ["0"] * 5, "unclean node shutdown")
            if long_run:
                event("shutdown", nodes=nodes)
            require(digest(evidence / "manifest.bin") == pin, "changed evidence manifest")
            output = offline(tag, "/load", "verify-sustain", "/out", args.seconds, *([pin] if two_hours else []))
            check_replay(evidence, pin, output)
        else:
            offline(tag, "/load", "verify", "/out")
        report = decode((evidence / "report.json").read_text())
        benchmark = decode((evidence / "benchmark.json").read_text())
        require(benchmark["rate"] == args.rate and benchmark["seconds"] == args.seconds and
                benchmark.get("resident_index", False) is resident and "packed_journal" not in benchmark and
                "trim_observer_wal" not in benchmark,
                "wrong workload profile")

        def audit(i, kind):
            home = homes[i]
            item = None
            if compact:
                data = home / "data"
                inspect = "observer-history" if trim and i == 4 else "history"
                item = decode(offline("-v", f"{data}:/data:ro", tag, "/load", inspect, "/data"))
                item["bytes"] = allocation(data, active=False)
            replica = "replica-resident" if resident else "replica"
            if packed:
                replica += "-packed"
            result = offline("-v", f"{home}/data:/data", tag, "/load", replica, "/out", "/data/qnr2.db")
            check_replica(result, report)
            event(kind, node=i, result=result, **profile)
            return item

        inventory = [audit(i, "replica") for i in range(5)]
        if compact:
            (evidence / "compact.json").write_text(json.dumps(inventory, indent=2) + "\n")
            if cold:
                restart_compact(nodes, homes, inventory, evidence, reserve, audit,
                                event if long_run else None, args.seconds, trim_observer_wal=trim)
            if long_run or trim:
                reserve()
                limits = dict(min_free_bytes=min(free_bytes))
                if long_run:
                    limits["min_available_bytes"] = min(available)
                event("limits", **limits)
            verify_options = {"manifest_pin": pin} if two_hours else {}
            metrics = sustained_check(evidence, args.seconds, compact=True, cold=cold, **verify_options, **profile)
        else:
            metrics = sustained_check(evidence, args.seconds, **profile) if sustained else check(evidence)
        summary = {"rate": args.rate, "seconds": args.seconds, "policy": args.policy,
                   "height": report["height"], "app_hash": report["app_hash"],
                   "resources": summarize(samples), **profile}
        if sustained:
            reserve()
            summary["manifest_sha256"] = pin
            if two_hours or trim:
                # Freeze both reports at the final cold audit. The publication
                # guard can still fail the run without changing that interval.
                summary.update(limits)
            else:
                summary["min_free_bytes"] = min(free_bytes)
                if long_run:
                    summary["min_available_bytes"] = min(available)
        (evidence / "summary.json").write_text(json.dumps(metrics, indent=2, allow_nan=False) + "\n")
        (evidence / "resources.json").write_text(json.dumps(summary, indent=2, allow_nan=False) + "\n")
    except Exception:
        for name in docker("ps", "-aq", "--filter", "label=" + label).split():
            print(docker("logs", "--tail", 5, name), flush=True)
        raise
    finally:
        for name in docker("ps", "-aq", "--filter", "label=" + label).split():
            docker("rm", "-f", name)
        if network:
            docker("network", "rm", network)
        docker("image", "rm", tag)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ("node", "load", "evidence"):
        parser.add_argument("--" + option, type=Path, required=True)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--rate", type=int, choices=(10, 50, 100))
    mode.add_argument("--sustain", action="store_true", help="measure signed execution at 110 offered TPS")
    parser.add_argument("--resident-index", action="store_true",
                        help="use a resident node index on all five homes and the sustained live driver")
    parser.add_argument("--packed-journal", action="store_true",
                        help="pack all five node journals and keep the driver and replay plain")
    parser.add_argument("--seconds", type=int, default=30, choices=(5, 30, 300, *LONG_RUNS))
    parser.add_argument("--compact-validators", action="store_true",
                        help="use pruned validators for a full sustained test")
    parser.add_argument("--cold-restart", action="store_true",
                        help="restart and audit all compact-profile nodes after the benchmark")
    parser.add_argument("--trim-observer-wal", action="store_true",
                        help="require natural observer WAL reclamation and an intact searchable archive")
    parser.add_argument("--policy", choices=("fifo", "fair"), default="fifo")
    args = parser.parse_args()
    if args.resident_index and not args.sustain:
        parser.error("--resident-index requires --sustain")
    if args.packed_journal and not args.sustain:
        parser.error("--packed-journal requires --sustain")
    if args.cold_restart and not args.compact_validators:
        parser.error("--cold-restart requires --compact-validators")
    if args.trim_observer_wal and not args.cold_restart:
        parser.error("--trim-observer-wal requires --cold-restart")
    if args.seconds in LONG_RUNS and not (args.sustain and args.compact_validators and args.cold_restart):
        parser.error("long runs require --sustain --compact-validators --cold-restart")
    if args.compact_validators and (not args.sustain or args.seconds not in (300, *LONG_RUNS)):
        parser.error("--compact-validators requires --sustain with 300, 1800 or 7200 seconds")
    if args.sustain:
        from check_qnr2_sustained import RATE
        if args.seconds == 5 or args.policy != "fifo":
            parser.error("--sustain requires 30, 300, 1800 or 7200 seconds and FIFO")
        args.rate = RATE
    elif args.seconds == 300:
        parser.error("300 seconds requires --sustain")
    os.umask(0o077)
    require(shutil.disk_usage(args.evidence.resolve().parent).free >= 4 << 30, "need 4 GiB free")
    args.evidence.mkdir(mode=0o700)
    status = args.evidence / "run-status.json"
    if args.seconds in LONG_RUNS:
        status.write_text('{"outcome":"incomplete"}\n')
    with tempfile.TemporaryDirectory(dir=args.evidence.resolve().parent, prefix=".rate-") as temp:
        run(args, Path(temp))
    if args.seconds in LONG_RUNS:
        status.write_text('{"outcome":"passed"}\n')


if __name__ == "__main__":
    main()
