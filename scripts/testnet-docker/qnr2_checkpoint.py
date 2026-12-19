#!/usr/bin/env python3
"""Recover one compact validator from an observer snapshot and spend through it."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import secrets
import shutil
import tempfile
import time

from check_qnr2_concurrent import check
from qnr2_concurrent import check_replica, digest
from qnr2_live import docker, require


SUBNET = "172.29.209.0/24"


def compare(source, restored, local):
    for key in ("height", "chain_id", "app_hash", "results_hash", "sha256", "snapshot_bytes"):
        require(source[key] == restored[key], f"wrong snapshot {key}")
    for key in ("height", "chain_id", "app_hash", "results_hash", "tip", "tip_app_hash",
                "tip_balances_sha256", "tip_live_atoms", "tip_gross_atoms", "tip_burned_atoms",
                "tip_fees_atoms", "tip_redeemed_atoms", "tip_rewards_atoms"):
        require(local[key] == restored[key], f"wrong local recovery {key}")
    require(0 < restored["height"] < restored["tip"], "missing replay tail")


def check_money(manifest, report, candidate):
    # The independent replay checked all spends and owner balances.
    # Empty blocks after its checkpoint do not move coins or charge fees.
    stride = 1952 + 8 + 32
    offsets = [44 + i * stride + 1952 + 8 for i in range(4)]
    owners = [manifest[k:k+32].hex() for k in offsets]
    state = {key: n for key, n in zip(owners, report["balances"]) if int(n)}
    raw = json.dumps(state, sort_keys=True, separators=(",", ":")).encode()
    require(candidate["tip_balances_sha256"] == sha256(raw).hexdigest(), "wrong owner balances")
    require(candidate["tip_fees_atoms"] == report["fees"] and
            candidate["tip_live_atoms"] == report["live"] and
            candidate["tip_redeemed_atoms"] == report["redeemed"] and
            candidate["tip_burned_atoms"] == report["burned"], "wrong fee split")


def inspect_export(tag, label, manifest, pin, path, archive, report):
    """Check the 50-grant rehearsal at H, without mounting a home or a scratch tree."""
    require(archive["height"] == report["height"] and report["transfers"] == 50 and
            report["claims"] == 0, "wrong inspection workload")
    line = docker("run", "--rm", "--label", label, "--network=none", "--read-only", "--pull=never",
                  "--user", f"{os.getuid()}:{os.getgid()}", "--env", "TMPDIR=/missing",
                  "-v", f"{manifest}:/manifest.bin:ro", "-v", f"{path}:/checkpoint:ro",
                  tag, "/node", "inspect-snapshot", "--experimental", "--manifest", "/manifest.bin",
                  "--manifest-pin", pin, "--file", "/checkpoint", "--snapshot-pin", archive["sha256"])
    seen = json.loads(line)
    # Compare execution totals with the verified report. The exporter's
    # tip may include security rewards earned after this checkpoint.
    expected = dict(chain_id=report["chain"], height=report["height"], successor_height=report["height"] + 1,
                    app_hash=report["app_hash"], results_hash=report["results_hash"], manifest_sha256=pin,
                    snapshot_sha256=archive["sha256"], snapshot_version=1, snapshot_bytes=path.stat().st_size,
                    max_snapshot_bytes=32 << 20, remaining_bytes=(32 << 20) - path.stat().st_size,
                    live_coins=50, max_live_coins=262143, remaining_live_coins=262093,
                    permanent_ids=100, records=151, rewards_atoms=report["subsidies"])
    for name in ("gross", "burned", "live", "unclaimed", "issued", "fees", "redeemed"):
        expected[name + "_atoms"] = report[name]
    require(isinstance(seen, dict) and seen.keys() == expected.keys(), "wrong inspection fields")
    for key, value in expected.items():
        require(type(seen[key]) is type(value) and seen[key] == value, f"wrong inspection {key}")
    require(digest(manifest) == pin and digest(path) == archive["sha256"] and
            seen["snapshot_bytes"] == archive["snapshot_bytes"], "changed inspection inputs")
    return seen


def cleanup(tag, network, label):
    # Include one-shot commands even after a client timeout.
    for name in docker("ps", "-aq", "--filter", "label=" + label).split():
        docker("rm", "-f", name)
    if network:
        docker("network", "rm", network)
    docker("image", "rm", tag)


def run(args, work):
    tag = "qnr2-checkpoint-" + secrets.token_hex(8)
    image, root, files = (work / name for name in ("image", "homes", "public"))
    out = args.evidence.resolve()
    files.mkdir(mode=0o700)
    image.mkdir()
    programs = ["node", "load"]
    if args.wallet:
        programs.append("wallet")
    for name in programs:
        shutil.copyfile(getattr(args, name), image / name)
        (image / name).chmod(0o755)
    (image / "Dockerfile").write_text("FROM scratch\nCOPY " + " ".join(programs) + " /\n")
    label = "qbtc.qnr2.checkpoint=" + tag
    common = ["--label", label, "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777",
              "--user", f"{os.getuid()}:{os.getgid()}", "--pull=never"]
    homes = [root / f"node{i}" for i in range(5)]
    keys = root / "coordinator"
    nodes = []
    network = None

    def start(i, pin=None):
        name = tag + "-" + str(i)
        docker("run", "-d", *common, "--network", tag, "--ip", f"172.29.209.{10+i}",
               "--name", name, "-v", f"{homes[i]}:/home", tag,
               "/node", "start", "--experimental", "--home", "/home", "--docker-subnet", SUBNET,
               *(["--snapshot-pin", pin] if pin else []))
        nodes.append(name)

    def wait(target):
        for _ in range(90):
            heights = json.loads(docker("exec", tag + "-4", "/load", "status", SUBNET))
            if len(heights) == 5 and min(heights) >= target and max(heights) - min(heights) <= 2:
                return min(heights)
            time.sleep(1)
        raise RuntimeError("nodes did not converge")

    def stop():
        docker("stop", "-t", 20, *nodes)
        require(docker("wait", *nodes).splitlines() == ["0"] * len(nodes), "unclean shutdown")
        docker("rm", *nodes)
        nodes.clear()

    def checkpoint(i, mode, height, name, *extra):
        line = docker("run", "--rm", *common, "--network=none", "-v", f"{homes[i]}:/home",
                      "-v", f"{files}:/public", tag, "/node", mode, "--experimental", "--home", "/home",
                      "--manifest-pin", manifest_pin, "--file", f"/public/{name}", "--height", height, *extra)
        row = json.loads(line)
        require(row["height"] == height and row["sha256"] == digest(files / name), "wrong export pin")
        return row

    docker("build", "--network=none", "-t", tag, image)
    try:
        network = docker("network", "create", "--internal", "--subnet", SUBNET, tag)
        docker("run", "--rm", *common, "--network=none", "-v", f"{work}:/work", tag,
               "/node", "init", "--experimental", "--root", "/work/homes",
               "--bench-grants", "50", "--compact-validators")
        manifest = (keys / "manifest.bin").read_bytes()
        manifest_pin = sha256(manifest).hexdigest()
        (out / "manifest.bin").write_bytes(manifest)
        print("Pinned manifest SHA-256", manifest_pin, flush=True)
        for i in range(5):
            start(i)
        height = wait(5) - 2
        stop()
        db, position = homes[0] / "data/qnr2.db", homes[0] / "validator/state.json"
        journal, signer = digest(db), digest(position)
        base = checkpoint(4, "snapshot", height, "base")
        local = checkpoint(0, "snapshot", height, "local")
        pin = base["sha256"]
        restored = checkpoint(0, "restore", height, "base", "--snapshot-pin", pin)
        compare(base, restored, local)
        require(digest(db) == journal and digest(position) == signer, "source or signer changed")
        start(0, pin)
        for i in range(1, 5):
            start(i)
        wait(restored["tip"] + 3)
        docker("run", "--rm", *common, "--network", tag, "-v", f"{out}:/out", "-v", f"{keys}:/keys:ro",
               tag, "/load", "bench", "/out", "/keys", SUBNET, "10", "5", timeout=180)
        require(digest(out / "manifest.bin") == manifest_pin, "manifest changed")
        report = json.loads((out / "report.json").read_text())
        require(report["transfers"] == 50 and report["height"] > restored["tip"], "wrong recovery load")
        wait(report["height"] + 2)
        if args.wallet:
            from qnr2_discovery import discovery, follow_discovery
            follow = follow_discovery(tag, common, files, out, manifest, manifest_pin, base, report["height"])
            wait(follow["height"] + 2)
        stop()
        require(digest(db) == journal, "restart wrote to the original journal")
        docker("run", "--rm", *common, "--network=none", "-v", f"{out}:/out:ro", tag, "/load", "verify", "/out")
        metrics = check(out)
        require(metrics["sent_in_window"] == 50 and metrics["acknowledgements"]["admitted"] == 50,
                "missing scheduled transfer")
        replicas = []
        for i, home in enumerate(homes):
            selected = [f"/data/qnr2-{pin}.db", pin] if i == 0 else ["/data/qnr2.db"]
            line = docker("run", "--rm", *common, "--network=none", "-v", f"{out}:/out:ro",
                          "-v", f"{home}/data:/data", tag, "/load", "replica", "/out", *selected)
            check_replica(line, report)
            replicas.append(line)
        latest = checkpoint(0, "snapshot", report["height"], "latest", "--source-pin", pin)
        archive = checkpoint(4, "snapshot", report["height"], "full")
        # Both homes have H+2. Their H+1 proof uses the canonical
        # embedded commit instead of potentially different seen votes.
        require(latest["sha256"] == archive["sha256"], "different re-export bytes")
        for row in (latest, archive):
            for key in ("height", "app_hash", "results_hash"):
                require(row[key] == report[key], f"wrong post-recovery {key}")
            check_money(manifest, report, row)
        # Take another base with both spent inputs and follow-up transfers.
        heights = {json.loads(x)["Height"] for x in (out / "transactions.jsonl").read_text().splitlines()}
        require(len(heights) >= 2, "need a nonempty suffix")
        first = min(heights)
        middle = checkpoint(0, "snapshot", first, "middle", "--source-pin", pin)
        normal = checkpoint(1, "snapshot", first, "normal")
        recovered = checkpoint(1, "restore", first, "middle", "--snapshot-pin", middle["sha256"])
        compare(middle, recovered, normal)
        check_money(manifest, report, recovered)
        summary = dict(manifest_sha256=manifest_pin, base=base, local=local, restored=restored,
                       latest=latest, archive=archive, replicas=replicas, metrics=metrics,
                       middle=middle, normal=normal, recovered=recovered)
        if args.inspect:
            summary["inspection"] = inspect_export(tag, label, out / "manifest.bin", manifest_pin,
                                                   files / "full", archive, report)
        if args.wallet:
            matched = checkpoint(4, "snapshot", follow["height"], "follow")
            for key in ("height", "chain_id", "app_hash", "results_hash"):
                require(follow[key] == matched[key], f"wrong live discovery {key}")
            check_money(manifest, report, matched)
            summary["follow"] = dict(**follow, observer=matched)
            summary["discovery"] = discovery(tag, common, files, out, manifest, summary)
        (out / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")
        print(json.dumps(dict(height=report["height"], app_hash=report["app_hash"],
                              transfers=report["transfers"], recovered_from=height)), flush=True)
    finally:
        cleanup(tag, network, label)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("node", "load", "evidence"):
        parser.add_argument("--" + arg, type=Path, required=True)
    parser.add_argument("--inspect", action="store_true", help="verify the public export in a read-only container")
    parser.add_argument("--wallet", type=Path, help="also check live and historical owner discovery")
    args = parser.parse_args()
    require(all(p.is_file() for p in (args.node, args.load)), "expected Linux binaries")
    require(not args.wallet or args.wallet.is_file(), "expected a Linux wallet binary")
    os.umask(0o077)
    args.evidence.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(dir=args.evidence.resolve().parent) as work:
        run(args, Path(work))


if __name__ == "__main__":
    main()
