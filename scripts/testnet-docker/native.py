#!/usr/bin/env python3
"""Rehearse QNR1 on a fresh internal Docker bridge on a Linux host."""

import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import tempfile
import time

import assets
from assets import checkpoint, require, seconds
from bootstrap import docker, run, save


GRANT = 100 * 10**18
ONLINE = (0, 1, 2, 4)


def atoms(value):
    require(isinstance(value, str) and re.fullmatch("0|[1-9][0-9]*", value), "invalid atom count")
    return int(value)


def fixture(genesis):
    """Read the public payout bindings from the single-grant QNR1 profile."""
    encoded = genesis["app_state"]
    raw = base64.urlsafe_b64decode(encoded + "=" * (-len(encoded) % 4))
    size = 1952 + 8 + 32
    require(raw[:4] == b"QNR1" and len(raw) == 44 + 4 * size + 4 + 57, "wrong QNR1 profile")
    validators, owners = [], []
    for i in range(4):
        start = 44 + i * size
        record = raw[start:start + size]
        require(int.from_bytes(record[1952:-32], "little") == 1, "expected equal voting power")
        validators.append(hashlib.sha256(record[:1952]).hexdigest()[:40])
        owners.append(record[-32:].hex())
    require(validators == sorted(set(validators)), "wrong validator order")
    require(int.from_bytes(raw[-61:-57], "little") == 1 and raw[-57] == 0 and
            int.from_bytes(raw[-56:-40], "little") == GRANT and
            int.from_bytes(raw[-8:], "little") == 1, "wrong genesis grant")
    require(len(set(owners + [raw[-40:-8].hex()])) == 5, "duplicate fixture owner")
    return validators, owners


def verify_report(report, chain, height, owners, payments):
    """Independently reconcile every reported balance with the two authorized spends."""
    require(report["chain_id"] == chain and report["height"] == height, "wrong chain or height")
    for key in ("block_hash", "successor_hash", "app_hash", "results_hash"):
        require(re.fullmatch("[0-9a-f]{64}", report[key]), "invalid " + key)
    votes = report["participation"]
    require(len(votes) == 4 and votes.count("commit") >= 3 and
            set(votes) <= {"commit", "absent", "nil"}, "invalid participation")
    require(report["transactions"] == [p["tx_hash"] for p in payments if p["height"] == height],
            "unexpected transaction history")
    # CometBFT hashes an empty tree or one empty ExecTxResult leaf.
    result = hashlib.sha256(b"\x00" if report["transactions"] else b"").hexdigest()
    require(report["results_hash"] == result, "wrong transaction results")
    rewards = list(map(atoms, report["rewards"]))
    require(len(rewards) == 4, "expected four reward counters")
    issued = dict(mining=str(GRANT), quiz="0", security=str(sum(rewards)),
                  treasury="0", contributors="0", reserve="0")
    require(report["issued"] == issued and atoms(report["gross"]) == GRANT + sum(rewards),
            "issuance mismatch")
    require(atoms(report["burned"]) == len(payments), "fee mismatch")
    require(atoms(payments[0]["amount"]) == GRANT - 1, "grant not spent in full")
    balances = dict(zip(owners, rewards))
    if len(payments) == 2:
        balances[owners[0]] -= atoms(payments[1]["amount"]) + 1
        require(balances[owners[0]] >= 0, "reward overspend")
    for payment in payments:
        require(payment["to"] not in balances, "duplicate destination")
        balances[payment["to"]] = atoms(payment["amount"])
    require(report["balances"] == {k: str(v) for k, v in balances.items() if v}, "wrong owner balances")
    require(sum(balances.values()) == atoms(report["outstanding"]) ==
            atoms(report["gross"]) - len(payments), "supply mismatch")
    return rewards


def verify_interval(previous, proof, before, slot):
    require(previous["successor_hash"] == proof["block_hash"], "inconsistent outage history")
    require(proof["participation"][slot] == "absent", "stopped validator voted")
    require(proof["rewards"][slot] == before["rewards"][slot], "offline payout")
    online = [i for i in range(4) if i != slot]
    require(all(proof["participation"][i] == "commit" for i in online), "missing online vote")
    gains = {atoms(proof["rewards"][i]) - atoms(previous["rewards"][i]) for i in online}
    require(len(gains) == 1 and min(gains) >= 0, "unequal or negative online rewards")


def canonical(report):
    # Pretty-printed checkpoints may change whitespace and key order only.
    return json.dumps(report, sort_keys=True, separators=(",", ":"), allow_nan=False).encode()


def unique_fields(pairs):
    fields = dict(pairs)
    require(len(fields) == len(pairs), "duplicate evidence field")
    return fields


def digest(path):
    require(path.is_file() and not path.is_symlink(), f"expected regular file {path.name}")
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def archive_name(index, height):
    return f"node{index}-{height}.qnr1"


class Rehearsal(assets.Rehearsal):
    def __init__(self, binary, network, work, evidence):
        super().__init__(binary, network, work, evidence)
        self.name = "qnr1-" + secrets.token_hex(8)

    def provision(self, stack):
        self.chain = run([self.binary, "init", "--experimental", "--root", self.homes,
                          "--port-base", 28656]).decode().strip()
        self.genesis = self.evidence / "genesis.json"
        shutil.copyfile(self.homes / "node4/config/genesis.json", self.genesis)
        self.genesis_sha256 = digest(self.genesis)
        print(f"Genesis SHA-256: {self.genesis_sha256}", flush=True)
        self.archives = {}
        (self.evidence / "archives").mkdir()
        raw = self.genesis.read_bytes()
        doc = json.loads(raw)
        require(doc["chain_id"] == self.chain, "different genesis chain")
        slots, self.owners = fixture(doc)
        self.validators = []
        for i in range(5):
            home = self.homes / f"node{i}"
            require((home / "config/genesis.json").read_bytes() == raw, "different genesis")
            if i < 4:
                pub = bytes.fromhex(json.loads((home / "qnr1.json").read_text())["Validator"])
                self.validators.append(hashlib.sha256(pub).hexdigest()[:40])
            else:
                require(not (home / "validator").exists(), "unexpected observer signer")
        require(sorted(self.validators) == slots, "validator identity mismatch")
        self.slot = slots.index(self.validators[3])
        self.launch(stack)

    def export(self, index, height):
        name = archive_name(index, height)
        archive = self.evidence / "archives" / name
        data = run([self.binary, "report", *self.args(index, height), "--archive", archive], timeout=90)
        self.archives[name] = digest(archive)
        return data

    def audit(self, height, indices=range(5), export=False):
        self.ready(height + 1, indices)
        report = json.loads(self.export(4, height) if export else self.report(4, height))
        verify_report(report, self.chain, height, self.owners, self.payments)
        return report

    def pay(self, wallet, anchor):
        checkpoint()
        recipient = secrets.token_hex(32)
        start = time.monotonic()
        data = run([self.binary, "spend", *self.args(0, anchor),
                    "--wallet", self.homes / (wallet + ".wallet"), "--to", recipient], timeout=90)
        elapsed = seconds(start)
        receipt = json.loads(data)
        height = receipt["height"]
        require(set(receipt) == {"height", "tx_hash", "amount"} and type(height) is int and
                height > anchor and re.fullmatch("[0-9a-f]{64}", receipt["tx_hash"]) and
                atoms(receipt["amount"]) > 0, "invalid payment receipt")
        self.payments.append(dict(receipt, to=recipient, source=wallet, anchor=anchor, confirmation_s=elapsed))
        report = self.audit(height, export=True)
        save(self.evidence / (wallet + ".json"), report)
        print(f"Confirmed {wallet} payment at {height}, fee 1 atom, elapsed {elapsed}s", flush=True)
        return report

    def exercise(self):
        self.ready(3)
        grant = self.pay("grant", 2)
        for h in range(grant["height"], grant["height"] + 20):
            anchor = grant if h == grant["height"] else self.audit(h)
            if atoms(anchor["rewards"][0]) > 1:
                break
        else:
            raise RuntimeError("slot zero earned no spendable reward")
        if h != grant["height"]:
            require(canonical(json.loads(self.export(4, h))) == canonical(anchor), "reward anchor changed")
            save(self.evidence / "reward-anchor.json", anchor)
        paid = self.pay("reward0", h)
        require(atoms(self.payments[1]["amount"]) + 1 <= atoms(anchor["rewards"][0]),
                "payment exceeds anchored reward")

        checkpoint()
        docker("stop", "-t", 15, self.ids[3])
        state = assets.inventory([self.ids[3]])[0]["State"]
        require(not state["Running"] and state["ExitCode"] == 0, "unclean shutdown")
        baseline = self.ready(paid["height"] + 1, ONLINE)
        # Skip votes cast before shutdown and measure a complete reward interval.
        before = self.audit(baseline + 2, ONLINE, export=True)
        save(self.evidence / "outage-start.json", before)
        outage = []
        for h in range(baseline + 3, baseline + 23):
            proof = self.audit(h, ONLINE, export=True)
            previous = outage[-1] if outage else before
            verify_interval(previous, proof, before, self.slot)
            outage.append(proof)
            if len(outage) >= 2 and all(atoms(proof["rewards"][i]) > atoms(before["rewards"][i])
                                        for i in range(4) if i != self.slot):
                break
        else:
            raise RuntimeError("no payout to the remaining validators")
        save(self.evidence / "outage.json", outage)
        tip = self.ready(h + 1, ONLINE)
        checkpoint()
        started = time.monotonic()
        docker("start", self.ids[3])
        self.ready(tip)
        caught_up = seconds(started)
        self.check_containers()
        for height in range(tip + 2, tip + 22):
            final = self.audit(height)
            if (final["participation"][self.slot] == "commit" and
                    atoms(final["rewards"][self.slot]) > atoms(proof["rewards"][self.slot])):
                break
        else:
            raise RuntimeError("validator did not resume voting and earning")
        resumed = seconds(started)
        save(self.evidence / "rejoined.json", final)
        reports = [self.export(i, height) for i in range(5)]
        require(len(set(reports)) == 1 and canonical(json.loads(reports[0])) == canonical(final), "five authenticated reports differ")
        for i, data in enumerate(reports):
            (self.evidence / f"node{i}.json").write_bytes(data)
        require(not (self.homes / "node4/validator").exists(), "observer signer created")
        return dict(genesis_sha256=self.genesis_sha256, archives=self.archives, outage_end=proof["height"],
                    chain_id=self.chain, height=height, block_hash=final["block_hash"],
                    successor_hash=final["successor_hash"], app_hash=final["app_hash"],
                    results_hash=final["results_hash"], payments=self.payments, validators=self.validators,
                    stopped_at=baseline, stopped_slot=self.slot, recovery_target=tip, caught_up_s=caught_up,
                    resumed_vote_height=height - 1, resumed_vote_s=resumed)


def verify_evidence(binary, evidence, genesis_sha256, height, result=None):
    """Authenticate all checkpoints without Docker, live RPC, node homes or wallets."""
    genesis = evidence / "genesis.json"
    require(digest(genesis) == genesis_sha256, "genesis digest mismatch")
    if result is None:
        result = json.loads((evidence / "result.json").read_bytes(), object_pairs_hook=unique_fields)
    require(result["genesis_sha256"] == genesis_sha256, "unexpected recorded genesis")
    require(type(height) is type(result["height"]) is int and height > 0 and result["height"] == height, "wrong final height")
    doc = json.loads(genesis.read_bytes())
    chain = doc["chain_id"]
    slots, owners = fixture(doc)
    require(chain == result["chain_id"] and sorted(result["validators"]) == slots, "wrong identity")
    slot = slots.index(result["validators"][3])
    require(type(result["stopped_slot"]) is int and result["stopped_slot"] == slot, "wrong stopped slot")
    payments = result["payments"]
    require([p["source"] for p in payments] == ["grant", "reward0"], "missing payments")
    for p in payments:
        require(type(p["height"]) is int and type(p["anchor"]) is int and
                re.fullmatch("[0-9a-f]{64}", p["to"]) and re.fullmatch("[0-9a-f]{64}", p["tx_hash"])
                and atoms(p["amount"]) > 0, "invalid saved receipt")
    grant, paid = payments
    require(grant["anchor"] == 2 < grant["height"] <= paid["anchor"] < paid["height"] and
            grant["tx_hash"] != paid["tx_hash"], "invalid payment sequence")
    stopped, end, tip = result["stopped_at"], result["outage_end"], result["recovery_target"]
    require(all(type(h) is int for h in (stopped, end, tip, result["resumed_vote_height"])) and
            paid["height"] < stopped and stopped + 4 <= end <= stopped + 22 and
            end < tip <= height - 2 and result["resumed_vote_height"] == height - 1,
            "invalid outage or rejoin heights")
    archives = evidence / "archives"
    require(archives.is_dir() and not archives.is_symlink(), "missing archive directory")
    checked = set()
    checkpoints = {}

    def read_report(name):
        path = evidence / (name + ".json")
        require(path.is_file() and not path.is_symlink(), f"missing report {name}")
        return path.read_bytes()

    def load(name):
        return json.loads(read_report(name), object_pairs_hook=unique_fields)

    def replay(index, h, expected):
        checkpoint()
        name = archive_name(index, h)
        path = archives / name
        require(name in result["archives"] and digest(path) == result["archives"][name],
                f"missing or damaged archive {name}")
        data = run([binary, "verify", "--experimental", "--genesis", genesis,
                    "--height", h, "--archive", path], timeout=90)
        report = json.loads(data)
        if h == height:
            require(data == read_report(f"node{index}"), f"final report bytes differ for node{index}")
        require(canonical(report) == canonical(expected), f"offline report mismatch for {name}")
        verify_report(report, chain, h, owners, [p for p in payments if p["height"] <= h])
        checked.add(name)
        if h < height:
            checkpoints[h] = report
        return report

    anchor = replay(4, grant["height"], load("grant"))
    if paid["anchor"] != grant["height"]:
        anchor = replay(4, paid["anchor"], load("reward-anchor"))
    require(atoms(paid["amount"]) + 1 <= atoms(anchor["rewards"][0]), "payment exceeds anchored reward")
    replay(4, paid["height"], load("reward0"))
    before = replay(4, stopped + 2, load("outage-start"))
    outage = load("outage")
    require(isinstance(outage, list) and len(outage) == end - stopped - 2, "incomplete outage history")
    previous = before
    for h, expected in enumerate(outage, stopped + 3):
        proof = replay(4, h, expected)
        verify_interval(previous, proof, before, slot)
        previous = proof
    require(all(atoms(previous["rewards"][i]) > atoms(before["rewards"][i])
                for i in range(4) if i != slot), "missing online payouts")
    final = load("rejoined")
    for i in range(5):
        replay(i, height, final)
    require(final["participation"][slot] == "commit" and
            atoms(final["rewards"][slot]) > atoms(previous["rewards"][slot]), "no resumed payout")
    require(all(result[k] == final[k] for k in ("block_hash", "successor_hash", "app_hash", "results_hash")),
            "final commitments differ")
    require(checked == set(result["archives"]) == {p.name for p in archives.iterdir()},
            "unexpected archive inventory")
    # Separate valid quorums can authenticate conflicting histories. Require
    # each earlier checkpoint to be part of the observer's final history.
    for h, expected in checkpoints.items():
        checkpoint()
        data = run([binary, "verify", "--experimental", "--genesis", genesis,
                    "--height", height, "--archive", archives / archive_name(4, height),
                    "--at", h], timeout=90)
        require(canonical(json.loads(data)) == canonical(expected),
                f"checkpoint {h} differs from final observer history")
    return len(checked)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--evidence", type=Path, help="new directory for a live rehearsal")
    mode.add_argument("--verify-evidence", type=Path, help="existing directory for offline replay")
    parser.add_argument("--genesis-sha256", help="trusted genesis digest for offline replay")
    parser.add_argument("--height", type=int, help="trusted final execution height for offline replay")
    parser.add_argument("--revision")
    parser.add_argument("--subnet", type=assets.subnet)
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, assets.request_stop)
    signal.signal(signal.SIGINT, assets.request_stop)
    os.umask(0o077)
    binary = args.binary.resolve(strict=True)
    if args.verify_evidence is not None:
        if (args.revision is not None or args.subnet is not None or
                not re.fullmatch("[0-9a-fA-F]{64}", args.genesis_sha256 or "") or not args.height or args.height < 1):
            parser.error("--verify-evidence requires --genesis-sha256 HEX and --height H only")
        count = verify_evidence(binary, args.verify_evidence, args.genesis_sha256.lower(), args.height)
        print(f"Verified {count} archives offline through execution height {args.height}")
        return
    if (not args.subnet or not re.fullmatch("[0-9a-f]{40}", args.revision or "") or
            args.genesis_sha256 is not None or args.height is not None):
        parser.error("--evidence requires --subnet and --revision with a full Git revision")
    require(run([binary, "revision", "--experimental"]).decode().strip() == args.revision,
            "binary revision mismatch")
    evidence = args.evidence.resolve()
    evidence.mkdir()
    with tempfile.TemporaryDirectory(prefix=".qnr1-", dir=evidence.parent) as directory:
        rehearsal = Rehearsal(binary, args.subnet, Path(directory), evidence)
        result = rehearsal.execute()
    checkpoint()
    verify_evidence(binary, evidence, rehearsal.genesis_sha256, result["height"], result)
    checkpoint()
    result.update(revision=args.revision)
    for label, path in (("binary", binary), ("harness", Path(__file__)),
                        ("assets", Path(assets.__file__)), ("bootstrap", Path(__file__).with_name("bootstrap.py"))):
        result[label + "_sha256"] = hashlib.sha256(path.read_bytes()).hexdigest()
    save(evidence / "result.json", result)
    print(f"Five matching reports at height {result['height']}: {result['app_hash']}")


if __name__ == "__main__":
    main()
