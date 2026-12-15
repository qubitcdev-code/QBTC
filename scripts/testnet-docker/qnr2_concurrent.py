#!/usr/bin/env python3
"""Run one concurrent QNR2 rate on a fresh local Docker network."""

import argparse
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


def run(args, work):
    tag = "qnr2-rate-" + secrets.token_hex(8)
    evidence = args.evidence.resolve()
    image = work / "image"
    image.mkdir()
    for name in ("node", "load"):
        shutil.copyfile(getattr(args, name), image / name)
        (image / name).chmod(0o755)
    (image / "Dockerfile").write_text("FROM scratch\nCOPY node load /\n")
    label = "qbtc.qnr2.concurrent=" + tag
    common = ["--label", label, "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777",
              "--user", f"{os.getuid()}:{os.getgid()}", "--pull=never"]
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
        samples.append(values)
        event("stats", phase=phase, **values)

    docker("build", "--network=none", "-t", tag, image)
    try:
        network = docker("network", "create", "--internal", "--subnet", SUBNET, tag)
        docker("run", "--rm", *common, "--network=none", "-v", f"{work}:/work",
               tag, "/node", "init", "--experimental", "--root", "/work/homes",
               "--bench-grants", args.rate * args.seconds)
        shutil.copyfile(wallet / "manifest.bin", evidence / "manifest.bin")
        policy = ["--fair"] if args.policy == "fair" else []
        for i, home in enumerate(homes):
            name = f"{tag}-{i}"
            docker("run", "-d", *common, "--network", tag, "--ip", f"172.29.198.{10+i}",
                   "--name", name, "--log-driver=json-file", "-v", f"{home}:/home", tag, "/node",
                   "start", "--experimental", "--home", "/home", "--docker-subnet", SUBNET, *policy)
            nodes.append(name)
        current = wait_ready(nodes)
        validators = [json.loads((home / "qnr2.json").read_text())["Validator"] for home in homes[:4]]
        event("ready", heights=current, duration=args.seconds, rate=args.rate, policy=args.policy,
              validators=validators, node_sha256=digest(image / "node"), load_sha256=digest(image / "load"),
              manifest_sha256=digest(evidence / "manifest.bin"))
        sample("before")
        driver = tag + "-load"
        docker("run", "-d", *common, "--network", tag, "--name", driver, "-v", f"{evidence}:/out",
               "-v", f"{wallet}:/keys:ro", tag, "/load", "bench", "/out", "/keys",
               SUBNET, args.rate, args.seconds)
        deadline = time.monotonic() + args.seconds + 360
        started = None
        next_sample = 0
        while docker("inspect", "-f", "{{.State.Running}}", driver) == "true":
            now = time.monotonic()
            require(now < deadline, "benchmark timeout")
            if started is None and (evidence / "started").exists():
                started = now
                event("load", rate=args.rate, seconds=args.seconds, policy=args.policy)
            if started is not None and now >= next_sample:
                sample("running")
                next_sample = now + 3
            time.sleep(0.2)
        require(docker("wait", driver) == "0", "driver failed")
        require(started is not None and len(samples) > 1, "missing load interval")
        current = wait_ready(nodes)
        sample("after")
        event("finished", heights=current, observed_seconds=time.monotonic() - started)
        docker("stop", "-t", 20, *nodes)
        offline = ["run", "--rm", *common, "--network=none", "-v", f"{evidence}:/out:ro"]
        docker(*offline, tag, "/load", "verify", "/out", timeout=600)
        report = json.loads((evidence / "report.json").read_text())
        benchmark = json.loads((evidence / "benchmark.json").read_text())
        require(benchmark["rate"] == args.rate and benchmark["seconds"] == args.seconds,
                "wrong workload profile")
        for i, home in enumerate(homes):
            result = docker(*offline, "-v", f"{home}/data:/data", tag, "/load", "replica",
                            "/out", "/data/qnr2.db", timeout=600)
            check_replica(result, report)
            event("replica", node=i, result=result)
        metrics = check(evidence)
        (evidence / "summary.json").write_text(json.dumps(metrics, indent=2, allow_nan=False) + "\n")
        summary = {"rate": args.rate, "seconds": args.seconds, "policy": args.policy,
                   "height": report["height"], "app_hash": report["app_hash"],
                   "resources": summarize(samples)}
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
    parser.add_argument("--rate", type=int, required=True, choices=(10, 50, 100))
    parser.add_argument("--seconds", type=int, default=30, choices=(5, 30))
    parser.add_argument("--policy", choices=("fifo", "fair"), default="fifo")
    args = parser.parse_args()
    os.umask(0o077)
    require(shutil.disk_usage(args.evidence.resolve().parent).free >= 4 << 30, "need 4 GiB free")
    args.evidence.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(dir=args.evidence.resolve().parent, prefix=".rate-") as temp:
        run(args, Path(temp))


if __name__ == "__main__":
    main()
