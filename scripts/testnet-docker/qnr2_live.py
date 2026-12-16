#!/usr/bin/env python3
"""Run a disposable QNR2 workload on a local Linux Docker host."""
import argparse
import json
import os
from pathlib import Path
from hashlib import sha256
import secrets
import shutil
import subprocess
import tempfile
import time


def docker(*args, timeout=120):
    prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
    return subprocess.check_output([*prefix, "docker", "--host", "unix:///var/run/docker.sock",
                                    *map(str, args)], timeout=timeout, text=True).strip()


def require(value, message):
    if not value:
        raise RuntimeError(message)


def run(args, work, retention=None):
    tag = "qnr2-live-" + secrets.token_hex(8)
    subnet = "172.29.202.0/24" if retention else "172.29.195.0/24"
    image = work / "image"
    image.mkdir()
    for name in ("node", "load"):
        shutil.copyfile(getattr(args, name), image / name)
        (image / name).chmod(0o755)
    (image / "Dockerfile").write_text("FROM scratch\nCOPY node load /\n")
    docker("build", "--network=none", "-t", tag, image)
    nodes = []
    live = []
    network = None
    common = ["--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777",
              "--user", f"{os.getuid()}:{os.getgid()}", "--pull=never"]
    evidence = args.evidence.resolve()
    root = work / "homes"
    wallet = root / "coordinator"
    ev = ["-v", f"{evidence}:/out"]
    journal = evidence / "events.jsonl"

    def event(kind, **fields):
        row = dict(time=time.time(), kind=kind, **fields)
        with journal.open("a") as f:
            print(json.dumps(row), file=f)
        if kind not in ("stats", "ready"):
            print(row, flush=True)

    def heights():
        return json.loads(docker("exec", nodes[4], "/load", "status", subnet))

    def sample():
        stats = docker("stats", "--no-stream", "--format", "{{.Name}} {{.CPUPerc}} {{.MemUsage}}", *nodes)
        paths = docker("inspect", "--format", "{{.LogPath}}", *nodes).splitlines()
        require(len(paths) == 5 and all(paths), "expected five Docker log files")
        prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
        sizes = subprocess.check_output([*prefix, "stat", "-c", "%s", "--", *paths], text=True)
        pids = docker("inspect", "--format", "{{.State.Pid}}", *nodes).splitlines()
        require(len(pids) == 5 and all(int(pid) > 0 for pid in pids), "missing validator PID")
        rss = [int(next(line for line in Path(f"/proc/{pid}/status").read_text().splitlines()
                        if line.startswith("VmRSS:")).split()[1]) for pid in pids]
        extra = {"stores": retention.sample(root)} if retention else {}
        event("stats", rss_kib=rss, usage=stats.splitlines(), log_bytes=list(map(int, sizes.split())),
              heights=heights(), **extra)

    try:
        network = docker("network", "create", "--internal", "--subnet", subnet, tag)
        docker("run", "--rm", *common, "--network=none", "-v", f"{work}:/work",
               tag, "/node", "init", "--experimental", "--root", "/work/homes",
               *(["--compact-validators"] if retention else []))
        shutil.copyfile(wallet / "manifest.bin", evidence / "manifest.bin")
        if retention:
            pin = sha256((wallet / "manifest.bin").read_bytes()).hexdigest()
            print("Pinned manifest SHA-256", pin, flush=True)
        for i in range(5):
            name = f"{tag}-{i}"
            docker("run", "-d", *common, "--network", tag, "--ip", f"{subnet.rsplit('.', 1)[0]}.{10+i}",
                   "--name", name, "--log-driver=json-file", "-v", f"{root}/node{i}:/home",
                   tag, "/node", "start", "--experimental", "--home", "/home", "--docker-subnet", subnet)
            nodes.append(name)
        for _ in range(90):
            if min(heights()) >= 2:
                break
            time.sleep(1)
        else:
            raise RuntimeError("network failed to start")
        validators = [json.loads((root / f"node{i}" / "qnr2.json").read_text())["Validator"]
                      for i in range(4)]
        event("ready", heights=heights(), duration=args.seconds, validators=validators)
        sample()
        driver = tag + "-load"
        docker("run", "-d", *common, "--network", tag, "--name", driver, *ev,
               "-v", f"{wallet}:/keys:ro", tag, "/load", "retention" if retention else "live", "/out", "/keys", subnet, f"{args.seconds}s")
        live.append(driver)
        start = None
        born = time.monotonic()
        restart = 0
        next_sample = 0
        while docker("inspect", "-f", "{{.State.Running}}", driver) == "true":
            now = time.monotonic()
            require(now-born < args.seconds+360, "driver timeout")
            if start is None and (evidence / "started").exists():
                start = now
                event("load")
            if start is not None and restart < len(args.cuts) and now-start >= args.cuts[restart]:
                before = heights()
                require(min(before) > 0 and max(before)-min(before) <= 3, "node behind before restart")
                event("stop", node=restart, heights=before)
                docker("stop", "-t", 15, nodes[restart])
                if retention:
                    require(docker("wait", nodes[restart]) == "0", "unclean stop")
                    retention.offline(root, restart, heights)
                else:
                    time.sleep(25 if args.seconds == 1800 else 10)
                after = heights()
                require(after[4] > before[4], "no progress during outage")
                docker("start", nodes[restart])
                event("start", node=restart, heights=after)
                for _ in range(100):
                    current = heights()
                    if min(current) > 0 and max(current)-min(current) <= 2:
                        break
                    time.sleep(1)
                else:
                    raise RuntimeError("catch-up timeout")
                event("recovered", node=restart, heights=current)
                if retention:
                    retention.recovered(root, restart)
                restart += 1
            if now >= next_sample:
                sample()
                next_sample = now + 30
            time.sleep(1)
        require(docker("wait", driver) == "0", "driver failed")
        require(start is not None and restart == len(args.cuts), "missing workload or restart")
        sample()
        event("finished", heights=heights(), elapsed=time.monotonic()-start)
        docker("stop", "-t", 20, *nodes)
        if retention:
            require(docker("wait", *nodes).splitlines() == ["0"] * 5, "unclean shutdown")
            retention.inspect(root, tag, common)
        replay = docker("run", "--rm", *common, "--network=none", *ev, tag, "/load", "verify", "/out", timeout=600)
        if retention:
            require(replay.startswith(f"manifest_sha256={pin}\n"), "manifest changed")
        for i in range(5):
            result = docker("run", "--rm", *common, "--network=none", *ev, "-v", f"{root}/node{i}/data:/data",
                            tag, "/load", "replica", "/out", "/data/qnr2.db", timeout=600)
            event("replica", node=i, result=result)
    except Exception:
        for name in nodes + live:
            print(name, docker("logs", "--tail", 5, name), flush=True)
        raise
    finally:
        for name in live + nodes:
            docker("rm", "-f", name)
        if network:
            docker("network", "rm", network)
        docker("image", "rm", tag)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    for option in ("node", "load", "evidence"):
        parser.add_argument("--" + option, type=Path, required=True)
    parser.add_argument("--seconds", type=int, choices=(60, 1800), default=1800)
    args = parser.parse_args()
    args.cuts = [20] if args.seconds == 60 else [240, 660, 1080, 1500]
    os.umask(0o077)
    args.evidence.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(dir=args.evidence.resolve().parent, prefix=".live-") as temp:
        run(args, Path(temp))
