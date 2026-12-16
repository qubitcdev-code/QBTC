#!/usr/bin/env python3
"""Exercise a pinned QNR2 wallet on an isolated Docker bridge."""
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

from qnr2_live import docker, require

SUBNET = "172.29.204.0/24"


def check_report(report, results):
    expected = dict(grant_atoms="100000000000000000000", fee_atoms="1",
                    slot0_atoms="99999999999999999991", slot1_atoms="8")
    require(all(report[k] == v for k, v in expected.items()), "incorrect wallet balances")
    require(all(re.fullmatch("[0-9a-f]{64}", report[k])
                for k in ("app_hash", "results_hash", "tx_hash", "successor", "body_id")),
            "invalid proof identifier")
    h = report["height"]
    require(type(h) is int and 0 < h <= report["checkpoint_height"] and report["index"] == 0,
            "invalid wallet heights")
    require(len(results) == 5, "expected four validators and an observer")
    for line in results:
        item = re.fullmatch(r"durable=(\d+) verified=(\d+) root=([0-9a-f]{64})", line)
        require(item and int(item[1]) >= h + 1 and int(item[2]) == h and item[3] == report["app_hash"],
                "durable replica disagreement")


def run(args, work):
    tag = "qnr2-wallet-" + secrets.token_hex(8)
    common = ["--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777",
              "--user", f"{os.getuid()}:{os.getgid()}", "--pull=never"]
    evidence = args.evidence.resolve()
    root = work / "homes"
    public, signing, client = (work / name for name in ("public", "signing", "client"))
    image = work / "image"
    for folder in (image, public, signing, client):
        folder.mkdir(mode=0o700)
    for name in ("node", "load", "wallet", "probe"):
        shutil.copyfile(getattr(args, name), image / name)
        (image / name).chmod(0o755)
    (image / "Dockerfile").write_text("FROM scratch\nCOPY node load wallet probe /\n")
    nodes, services = [], []
    network = None

    def stop(*containers):
        docker("stop", "-t", 20, *containers)
        require(docker("wait", *containers).splitlines() == ["0"] * len(containers), "unclean shutdown")

    def gateway(phase, digest, init):
        name = f"{tag}-{phase}"
        net = ["--network=none"] if phase == "invalid" else ["--network", tag]
        docker("run", "-d", *common, *net, "--name", name, "-v", f"{public}:/public:ro",
               "-v", f"{client}:/state", tag, "/wallet", "--experimental", "--rpc", "172.29.204.14:28665",
               "--manifest", "/public/manifest.bin", "--pin", digest, "--state", "/state/db",
               "--listen", "127.0.0.1:28700", *(["--init"] if init else []))
        services.append(name)
        return name

    def probe(phase, service=None):
        net = [f"--network=container:{service}"] if service else ["--network", tag]
        if phase == "offline":
            net = ["--network=none"]
        path = signing if phase == "first" else public
        access = "rw" if phase in ("first", "check") else "ro"
        output = docker("run", "--rm", *common, *net, "-e", f"QBTC_WALLET_PHASE={phase}",
                        "-e", f"QBTC_WALLET_PIN={pin}",
                        "-v", f"{path}:/keys:ro", "-v", f"{evidence}:/out:{access}", tag,
                        "/probe", "-test.run", "^TestWalletDocker$", "-test.v", "-test.timeout", "150s",
                        timeout=160)
        require("--- PASS: TestWalletDocker " in output, "probe was skipped")
        print(f"{phase} passed", flush=True)

    docker("build", "--network=none", "-t", tag, image)
    try:
        network = docker("network", "create", "--internal", "--subnet", SUBNET, tag)
        docker("run", "--rm", *common, "--network=none", "-v", f"{work}:/work",
               tag, "/node", "init", "--experimental", "--compact-validators", "--root", "/work/homes")
        source = root / "coordinator"
        manifest = (source / "manifest.bin").read_bytes()
        pin = sha256(manifest).hexdigest()
        print("Pinned manifest SHA-256", pin, flush=True)
        for folder in (public, signing, evidence):
            (folder / "manifest.bin").write_bytes(manifest)
        shutil.copyfile(source / "slot0.seed", signing / "slot0.seed")
        bad = gateway("invalid", "0"*64 if pin != "0"*64 else "1"*64, True)
        require(docker("wait", bad, timeout=10) == "1" and not (client / "db").exists(),
                "wrong pin did not fail before initialization")
        for i in range(5):
            name = f"{tag}-{i}"
            docker("run", "-d", *common, "--network", tag, "--ip", f"172.29.204.{10+i}",
                   "--name", name, "-v", f"{root}/node{i}:/home", tag, "/node", "start",
                   "--experimental", "--home", "/home", "--docker-subnet", SUBNET)
            nodes.append(name)
        for _ in range(90):
            if min(json.loads(docker("exec", nodes[4], "/load", "status", SUBNET))) >= 3:
                break
            time.sleep(1)
        else:
            raise RuntimeError("network failed to start")
        for phase in ("first", "reopen"):
            service = gateway(phase, pin, phase == "first")
            probe(phase, service)
            stop(service)
            require((client / "db" / "checkpoint.db").stat().st_size > 0, "no wallet checkpoint")
        probe("check")
        stop(*nodes)
        require((evidence / "manifest.bin").read_bytes() == manifest, "manifest changed")
        probe("offline")
        results = []
        for i in range(5):
            result = docker("run", "--rm", *common, "--network=none", "-v", f"{evidence}:/out:ro",
                            "-v", f"{root}/node{i}/data:/data", tag, "/load", "replica",
                            "/out", "/data/qnr2.db")
            results.append(result)
        report = json.loads((evidence / "report.json").read_text())
        check_report(report, results)
        summary = dict(manifest_sha256=pin, replicas=results, wallet=report)
        (evidence / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
        print(json.dumps(summary), flush=True)
    finally:
        for name in services + nodes:
            docker("rm", "-f", name)
        if network:
            docker("network", "rm", network)
        docker("image", "rm", tag)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ("node", "load", "wallet", "probe", "evidence"):
        parser.add_argument("--" + option, type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    args.evidence.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(dir=args.evidence.resolve().parent, prefix=".wallet-") as temp:
        try:
            run(args, Path(temp))
        except subprocess.CalledProcessError as error:
            if error.stdout:
                print(error.stdout[-2000:])
            raise
