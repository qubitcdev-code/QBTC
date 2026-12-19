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
MAX_IDS = 2_097_152
V1 = b"QNR2/SNAPSHOT/1\0"
V3 = b"QNR2/SNAPSHOT/3\0"


def compare(source, restored, local):
    for key in ("height", "chain_id", "app_hash", "results_hash", "sha256", "snapshot_bytes"):
        require(source[key] == restored[key], f"wrong snapshot {key}")
    for key in ("height", "chain_id", "app_hash", "results_hash", "tip", "tip_app_hash",
                "tip_balances_sha256", "tip_live_atoms", "tip_gross_atoms", "tip_burned_atoms",
                "tip_fees_atoms", "tip_redeemed_atoms", "tip_rewards_atoms"):
        require(local[key] == restored[key], f"wrong local recovery {key}")
    require(0 < restored["height"] < restored["tip"], "missing replay tail")


def compare_formats(default, paged, v1, v3):
    # On the same stopped observer, the only differences are the framing
    # and the encoding of the 50 grant IDs and 50 accepted transfers.
    for key in ("chain_id", "height", "app_hash", "results_hash"):
        require(default[key] == paged[key], f"formats disagree on {key}")
    require(v1.startswith(V1) and v3.startswith(V3), "wrong snapshot magic")
    base = int.from_bytes(v3[16:20], "little")
    require(int.from_bytes(v3[20:24], "little") == 100 and base >= 24 and len(v3) == base + 100 * 32,
            "wrong paged framing")
    ids = b"".join(b"I" + v3[k:k+32] + b"\x01" for k in range(base, len(v3), 32))
    require(v1 == V1 + v3[24:base] + ids, "paged export changed default snapshot bytes")


def check_window(window, pin, start, payments, exports, paged=False):
    # Every transfer spends one output and creates one in this rehearsal.
    tip = window["tip"]
    require(window["manifest_sha256"] == pin and window["chain_id"] == exports[0]["chain_id"],
            "wrong window identity")
    limit = (96 if paged else 32) << 20
    require(window["max_snapshot_bytes"] == limit and window["max_live_coins"] == 262143,
            "wrong snapshot limits")
    require(window.get("max_permanent_ids") == MAX_IDS if paged else "max_permanent_ids" not in window,
            "wrong window ID limit")
    require(tip == exports[-1]["tip"] and 1 <= tip - start <= 79 and
            window["latest_fitting_height"] == tip - 1 and
            [r["height"] for r in window["rows"]] == list(range(start, tip)), "wrong window range")
    for r in window["rows"]:
        ids = 50 + sum(h <= r["height"] for h in payments)
        require(r["permanent_ids"] == ids and r["live_coins"] == 50 and r["records"] == ids + 51,
                "wrong window record counts")
        size = 164 + r["certificate_bytes"] + r["journal_bytes"] + 421 + 50 * 94
        size += 8 + ids * 32 if paged else ids * 34
        require(r.get("fits_ids") is True if paged else "fits_ids" not in r, "wrong window ID fit")
        require(r["fits_bytes"] is True and r["fits_coins"] is True and r["required_bytes"] == size and
                type(r["snapshot_version"]) is int and r["snapshot_version"] == (3 if paged else 1),
                "wrong snapshot sizing")
    for export in exports:
        row = window["rows"][export["height"] - start]
        require(row["required_bytes"] == export["snapshot_bytes"] and
                all(row[k] == export[k] for k in ("height", "app_hash", "results_hash")),
                "window disagrees with export")


def measure_window(tag, common, home, pin, start, payments, exports, source=None, paged=False):
    # Stage only the stopped engine, identity and selected application.
    # Neither the signer nor the original home is mounted in this container.
    name = f"qnr2-{source}.db" if source else "qnr2.db"
    with tempfile.TemporaryDirectory(dir=home.parent) as tmp:
        copy = Path(tmp)
        for folder in ("config", "data"):
            (copy / folder).mkdir(mode=0o700)
        files = ["qnr2.json", "config/genesis.json", "data/" + name]
        if (home / "data/qnr2-retention").exists():
            files.append("data/qnr2-retention")
        for item in files:
            shutil.copy(home / item, copy / item)
        for store in ("state.db", "blockstore.db"):
            shutil.copytree(home / "data" / store, copy / "data" / store)
        before = digest(copy / "data" / name)
        output = docker("run", "--rm", *common, "--network=none", "-v", f"{copy}:/home", tag,
                        "/node", "snapshot-window", "--experimental", "--home", "/home",
                        "--height", start, "--manifest-pin", pin, *(["--source-pin", source] if source else []),
                        *(["--paged"] if paged else []))
        require(digest(copy / "data" / name) == before, "window changed the application file")
        window = json.loads(output)
        check_window(window, pin, start, payments, exports, paged=paged)
        return window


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


def inspect_export(tag, label, manifest, pin, path, archive, report, paged=False):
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
    limit = (96 if paged else 32) << 20
    expected = dict(chain_id=report["chain"], height=report["height"], successor_height=report["height"] + 1,
                    app_hash=report["app_hash"], results_hash=report["results_hash"], manifest_sha256=pin,
                    snapshot_sha256=archive["sha256"], snapshot_version=3 if paged else 1, snapshot_bytes=path.stat().st_size,
                    max_snapshot_bytes=limit, remaining_bytes=limit - path.stat().st_size,
                    live_coins=50, max_live_coins=262143, remaining_live_coins=262093,
                    permanent_ids=100, records=151, rewards_atoms=report["subsidies"])
    if paged:
        expected.update(max_permanent_ids=MAX_IDS, remaining_permanent_ids=MAX_IDS - 100, id_pages=1)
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

    def checkpoint(i, mode, height, name, *extra, paged=args.paged):
        line = docker("run", "--rm", *common, "--network=none", "-v", f"{homes[i]}:/home",
                      "-v", f"{files}:/public", tag, "/node", mode, "--experimental", "--home", "/home",
                      "--manifest-pin", manifest_pin, "--file", f"/public/{name}", "--height", height, *extra,
                      *(["--paged"] if mode == "snapshot" and paged else []))
        row = json.loads(line)
        require(row["height"] == height and row["sha256"] == digest(files / name), "wrong export pin")
        with (files / name).open("rb") as f:
            require(f.read(16) == (V3 if paged else V1), "unexpected snapshot format")
        require(row["snapshot_bytes"] == (files / name).stat().st_size, "wrong export length")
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
        payments = [json.loads(x)["Height"] for x in (out / "transactions.jsonl").read_text().splitlines()]
        heights = set(payments)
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
        if args.paged:
            default = checkpoint(4, "snapshot", report["height"], "default", paged=False)
            compare_formats(default, archive, (files / "default").read_bytes(), (files / "full").read_bytes())
            summary["default_export"] = default
        if args.window:
            # The final row uses this node's seen commit. The nodes can have
            # different tips or vote sets at their respective tips.
            tail = checkpoint(0, "snapshot", latest["tip"] - 1, "tail", "--source-pin", pin)
            end = checkpoint(4, "snapshot", archive["tip"] - 1, "end")
            summary["window_exports"] = dict(restored=tail, archive=end)
            summary["windows"] = dict(
                restored=measure_window(tag, common, homes[0], manifest_pin, height, payments,
                                        [base, middle, latest, tail], pin, paged=args.paged),
                archive=measure_window(tag, common, homes[4], manifest_pin, height, payments,
                                       [base, normal, archive, end], paged=args.paged))
        if args.inspect:
            summary["inspection"] = inspect_export(tag, label, out / "manifest.bin", manifest_pin,
                                                   files / "full", archive, report, paged=args.paged)
            if args.paged:
                summary["default_inspection"] = inspect_export(tag, label, out / "manifest.bin", manifest_pin,
                                                               files / "default", default, report)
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
    parser.add_argument("--window", action="store_true", help="compare retained heights with measured exports")
    parser.add_argument("--paged", action="store_true", help="exercise v3 exports and compare the ordinary v1 file")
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
