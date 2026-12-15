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


class Rehearsal(assets.Rehearsal):
    def __init__(self, binary, network, work, evidence):
        super().__init__(binary, network, work, evidence)
        self.name = "qnr1-" + secrets.token_hex(8)

    def provision(self, stack):
        self.chain = run([self.binary, "init", "--experimental", "--root", self.homes,
                          "--port-base", 28656]).decode().strip()
        self.genesis = self.evidence / "genesis.json"
        shutil.copyfile(self.homes / "node4/config/genesis.json", self.genesis)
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

    def audit(self, height, indices=range(5)):
        self.ready(height + 1, indices)
        report = json.loads(self.report(4, height))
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
        self.payments.append(dict(receipt, to=recipient, source=wallet, confirmation_s=elapsed))
        report = self.audit(height)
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
        paid = self.pay("reward0", h)
        require(atoms(self.payments[1]["amount"]) + 1 <= atoms(anchor["rewards"][0]),
                "payment exceeds anchored reward")

        checkpoint()
        docker("stop", "-t", 15, self.ids[3])
        state = assets.inventory([self.ids[3]])[0]["State"]
        require(not state["Running"] and state["ExitCode"] == 0, "unclean shutdown")
        baseline = self.ready(paid["height"] + 1, ONLINE)
        # Skip votes cast before shutdown and measure a complete reward interval.
        before = self.audit(baseline + 2, ONLINE)
        save(self.evidence / "outage-start.json", before)
        outage = []
        for h in range(baseline + 3, baseline + 23):
            proof = self.audit(h, ONLINE)
            previous = outage[-1] if outage else before
            require(previous["successor_hash"] == proof["block_hash"], "inconsistent outage history")
            require(proof["participation"][self.slot] == "absent", "stopped validator voted")
            require(proof["rewards"][self.slot] == before["rewards"][self.slot], "offline payout")
            online = [i for i in range(4) if i != self.slot]
            require(all(proof["participation"][i] == "commit" for i in online), "missing online vote")
            gains = {atoms(proof["rewards"][i]) - atoms(previous["rewards"][i]) for i in online}
            require(len(gains) == 1 and min(gains) >= 0, "unequal or negative online rewards")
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
        reports = [self.report(i, height) for i in range(5)]
        require(len(set(reports)) == 1 and json.loads(reports[0]) == final, "five authenticated reports differ")
        for i, data in enumerate(reports):
            (self.evidence / f"node{i}.json").write_bytes(data)
        require(not (self.homes / "node4/validator").exists(), "observer signer created")
        return dict(chain_id=self.chain, height=height, block_hash=final["block_hash"],
                    successor_hash=final["successor_hash"], app_hash=final["app_hash"],
                    results_hash=final["results_hash"], payments=self.payments, validators=self.validators,
                    stopped_at=baseline, stopped_slot=self.slot, recovery_target=tip, caught_up_s=caught_up,
                    resumed_vote_height=height - 1, resumed_vote_s=resumed)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--subnet", type=assets.subnet, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    require(re.fullmatch("[0-9a-f]{40}", args.revision), "expected full Git revision")
    signal.signal(signal.SIGTERM, assets.request_stop)
    signal.signal(signal.SIGINT, assets.request_stop)
    os.umask(0o077)
    binary = args.binary.resolve(strict=True)
    require(run([binary, "revision", "--experimental"]).decode().strip() == args.revision,
            "binary revision mismatch")
    evidence = args.evidence.resolve()
    evidence.mkdir()
    with tempfile.TemporaryDirectory(prefix=".qnr1-", dir=evidence.parent) as directory:
        result = Rehearsal(binary, args.subnet, Path(directory), evidence).execute()
    checkpoint()
    result.update(revision=args.revision)
    for label, path in (("binary", binary), ("harness", Path(__file__)),
                        ("assets", Path(assets.__file__)), ("bootstrap", Path(__file__).with_name("bootstrap.py"))):
        result[label + "_sha256"] = hashlib.sha256(path.read_bytes()).hexdigest()
    save(evidence / "result.json", result)
    print(f"Five matching reports at height {result['height']}: {result['app_hash']}")


if __name__ == "__main__":
    main()
