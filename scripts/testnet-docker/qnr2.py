#!/usr/bin/env python3
"""Run a disposable signed QNR2 fixture using five private local Docker homes."""

import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tempfile


def require(condition, message):
    if not condition:
        raise ValueError(message)


def decode(value):
    data = base64.b64decode(value, validate=True)
    require(base64.b64encode(data).decode() == value, "noncanonical base64")
    return data


def atoms(value):
    require(isinstance(value, str) and re.fullmatch(r"0|[1-9][0-9]*", value), "invalid atom count")
    return int(value)


def check_result(reply, height):
    require(set(reply) == {"root", "report"} and re.fullmatch("[0-9a-f]{64}", reply["root"]),
            "invalid signed result")
    report = reply["report"]
    require(set(report) == {"height", "gross", "live", "burned", "unclaimed", "subsidies", "fees", "redeemed"},
            "unexpected accounting fields")
    require(report["height"] == height, "wrong execution height")
    outstanding = 0
    for field in ("subsidies", "fees", "redeemed"):
        require(len(report[field]) == 4, "expected four validator slots")
    for subsidy, fee, redeemed in zip(report["subsidies"], report["fees"], report["redeemed"]):
        left = atoms(subsidy) + atoms(fee) - atoms(redeemed)
        require(left >= 0, "overdrawn entitlement")
        outstanding += left
    require(outstanding == atoms(report["unclaimed"]), "unclaimed mismatch")
    require(atoms(report["gross"]) == atoms(report["live"]) + outstanding + atoms(report["burned"]),
            "conservation failure")


def check_schedule(report, height, offline_slot):
    """Independent integer oracle for the eight-height synthetic schedule."""
    duration = 3_155_673_600
    pool = 6_000_000 * 10**18
    times = (0, 1, 2, 3, duration - 1, duration, duration + 1, duration + 2)
    subsidies = [0] * 4
    fees = [0] * 4
    for h in range(2, height + 1):
        now = times[h - 1]
        start = max(times[h - 2], now - 10)
        delta = pool * now // duration - pool * start // duration if now < duration else 0
        for slot in range(4):
            if slot == offline_slot and 4 <= h <= 6:
                continue
            subsidies[slot] += delta // 4
            fees[slot] += {4: 15, 7: 16}.get(h, 0) // 8
    target = subsidies[0] + fees[0]
    redeemed = [target if height == 8 else 100 if height >= 3 else 0, 0, 0, 0]
    live = (992, 992, 1091, 1076, 1076, 1076, 1060, 959 + target)[height - 1]
    burned = (8, 8, 9, 21, 21, 21, 29, 30)[height - 1]
    for field, values in (("fees", fees), ("subsidies", subsidies), ("redeemed", redeemed)):
        require(list(map(atoms, report[field])) == values, f"{field} mismatch at {height}")
    require(atoms(report["live"]) == live and atoms(report["burned"]) == burned and
            atoms(report["gross"]) == 1000 + sum(subsidies), f"schedule mismatch at {height}")


def rehearse(call):
    keys = [call("gen", i) for i in range(4)]
    public = [decode(key) for key in keys]
    require(len(set(public)) == 4 and all(len(key) == 1952 for key in public), "invalid validator keys")
    frame = call("init", None, keys)
    require(set(frame) == {"manifest", "keys", "history"} and frame["history"] == [] and
            frame["keys"] == keys, "unexpected initial frame")
    manifest = decode(frame["manifest"])
    size = 1952 + 8 + 32
    ordered = sorted(public, key=lambda key: hashlib.sha256(key).digest()[:20])
    require(manifest[:4] == b"QNR2" and len(manifest) == 44 + 4 * size + 4 + 57 and
            manifest[4:36] == hashlib.sha256(b"".join(public)).digest() and
            [manifest[44+i*size:44+i*size+1952] for i in range(4)] == ordered,
            "manifest key mismatch")
    heights = []
    for height in range(1, 9):
        signatures = [""] * 4
        expected = None
        for i in range(4):
            if i == 3 and 3 <= height <= 5:
                continue
            result = call("step", i, frame)
            if height == 6 and i == 3:
                require(call("step", i, frame) == result, "lost reply retry mismatch")
            signatures[i] = result.pop("signature")
            require(len(decode(signatures[i])) == 3309, "wrong signature size")
            check_result(result, height)
            require(expected is None or result == expected, f"validator disagreement at {height}")
            expected = result
        frame["history"].append({"root": expected["root"], "signatures": signatures})
        observer = call("observe", 4, frame)
        check_result(observer, height)
        require(observer == expected, f"observer disagreement at {height}")
        check_schedule(observer["report"], height, ordered.index(public[3]))
        heights.append(observer)

    reopened = [call("observe", i, frame) for i in range(5)]
    require(all(reply == heights[-1] for reply in reopened), "reopen mismatch")
    require(call("verify", None, frame) == heights[-1], "offline verification mismatch")
    return {"frame": frame, "validators": keys, "heights": heights, "reopened": reopened}


def docker(*args, data=None):
    prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
    return subprocess.run([*prefix, "docker", "--host", "unix:///var/run/docker.sock", *args],
                          input=data, stdout=subprocess.PIPE, check=True, timeout=120).stdout


def run(binary):
    tag = "qnr2-" + secrets.token_hex(12)
    label = "qbtc.qnr2.run=" + tag
    with tempfile.TemporaryDirectory(prefix="qnr2-") as directory:
        root = Path(directory).resolve()
        context = root / "image"
        context.mkdir()
        lab = context / "lab"
        shutil.copyfile(binary, lab)
        lab.chmod(0o755)
        digest = hashlib.sha256(lab.read_bytes()).hexdigest()
        (context / "Dockerfile").write_text('FROM scratch\nCOPY lab /lab\nENTRYPOINT ["/lab"]\n')
        homes = [root / str(i) for i in range(5)]
        for home in homes:
            home.mkdir(mode=0o700)

        initialized = set()

        def call(command, index, payload=None):
            args = ["run", "--rm", "--label", label, "-i", "--network=none", "--pull=never", "--read-only",
                    "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777", "--user", f"{os.getuid()}:{os.getgid()}"]
            if index is not None:
                home = homes[index]
                db = home / "state.db"
                if index in initialized:
                    require(db.is_file() and db.stat().st_size > 0, "missing persistent ledger")
                args += ["--mount", f"type=bind,src={home},dst=/data", "--workdir", "/data"]
            data = b"" if payload is None else json.dumps(payload, allow_nan=False).encode()
            result = json.loads(docker(*args, tag, command, data=data))
            if index is not None:
                require((home / "seed").is_file() == (index != 4), "unexpected signing home")
                if command != "gen":
                    require(db.is_file() and db.stat().st_size > 0, "empty persistent ledger")
                    initialized.add(index)
            return result

        docker("build", "--network=none", "-t", tag, str(context))
        try:
            evidence = rehearse(call)
        finally:
            # A timed-out Docker client may leave a detached process.
            for container in docker("ps", "-aq", "--no-trunc", "--filter", "label=" + label).split():
                docker("rm", "-f", container.decode())
            docker("image", "rm", tag)
    evidence["result"] = {"binary_sha256": digest, "height": 8, "root": evidence["heights"][-1]["root"],
                          "validators": 4, "observers": 1, "offline_index": 3, "offline_heights": [3, 4, 5]}
    return evidence


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin", type=Path, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    args.evidence.mkdir(mode=0o700)
    evidence = run(args.bin)
    for name, value in evidence.items():
        with (args.evidence / (name + ".json")).open("x") as out:
            json.dump(value, out, sort_keys=True, indent=2, allow_nan=False)
            out.write("\n")
    print(json.dumps(evidence["result"], sort_keys=True))


if __name__ == "__main__":
    main()
