"""Offline checks for the QNR1 rehearsal. No daemon or network required."""

import base64
from contextlib import ExitStack
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import assets
import native


class NativeTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        evidence = self.root / "evidence"
        evidence.mkdir()
        self.lab = native.Rehearsal(self.root / "lab", assets.subnet("172.28.158.0/24"), self.root, evidence)
        self.lab.ids = list("abcde")
        self.keys = sorted((bytes([i]) * 1952 for i in range(4)), key=lambda k: hashlib.sha256(k).digest())
        self.owners = [bytes([i + 1]) * 32 for i in range(4)]
        self.destinations = ["aa" * 32, "bb" * 32]
        self.txids = ["cc" * 32, "dd" * 32]
        # Node 3 occupies slot zero, independent of directory order.
        self.order = [1, 2, 3, 0]
        self.stack = ExitStack()
        self.addCleanup(self.stack.close)
        self.launch = self.stack.enter_context(patch.object(self.lab, "launch"))
        self.stack.enter_context(patch.object(native, "run", self.cli))
        self.stack.enter_context(patch.object(native.secrets, "token_hex", side_effect=self.destinations))
        self.stack.enter_context(patch.object(assets, "inventory", return_value=[
            {"State": {"Running": False, "ExitCode": 0}}]))
        self.control = self.stack.enter_context(patch.object(native, "docker"))
        self.lab.ready = lambda target, *args: target
        self.lab.check_containers = lambda: None
        self.lab.report = self.report
        self.lab.provision(self.stack)

    def cli(self, args, **kwargs):
        if args[1] == "init":
            one = (1).to_bytes(8, "little")
            manifest = b"QNR1" + bytes(40)
            for key, owner in zip(self.keys, self.owners):
                manifest += key + one + owner
            manifest += (1).to_bytes(4, "little") + b"\0" + native.GRANT.to_bytes(16, "little") + bytes(32) + one
            doc = dict(chain_id="test", app_state=base64.urlsafe_b64encode(manifest).decode().rstrip("="))
            for i in range(5):
                home = self.lab.homes / f"node{i}"
                (home / "config").mkdir(parents=True)
                (home / "config/genesis.json").write_text(json.dumps(doc))
                if i < 4:
                    (home / "qnr1.json").write_text(json.dumps({"Validator": self.keys[self.order[i]].hex()}))
            (self.lab.homes / "grant.wallet").write_text("never export this")
            return b"test"
        self.assertEqual(args[1], "spend")
        index = len(self.lab.payments)
        self.assertEqual(args[args.index("--wallet") + 1].name, ["grant.wallet", "reward0.wallet"][index])
        self.assertEqual(args[args.index("--to") + 1], self.destinations[index])
        self.assertEqual(args[args.index("--height") + 1], [2, 4][index])
        return json.dumps(dict(height=[4, 6][index], tx_hash=self.txids[index],
                               amount=[str(native.GRANT - 1), "9"][index])).encode()

    def report(self, node, height):
        count = 1 if height == 4 else 2
        offline = 9 <= height <= 12
        rewards = [min(height, 9) * 10 + max(0, height - 12) * 10] + [height * 10] * 3
        balances = {owner.hex(): str(value) for owner, value in zip(self.owners, rewards)}
        balances[self.destinations[0]] = str(native.GRANT - 1)
        if count == 2:
            balances[self.destinations[1]] = "9"
            balances[self.owners[0].hex()] = str(rewards[0] - 10)
        issued = dict(mining=str(native.GRANT), quiz="0", security=str(sum(rewards)),
                      treasury="0", contributors="0", reserve="0")
        gross = native.GRANT + sum(rewards)
        result = hashlib.sha256(b"\x00" if height in (4, 6) else b"").hexdigest()
        proof = dict(chain_id="test", height=height, app_hash="11" * 32, results_hash=result,
                     block_hash=f"{height:064x}", successor_hash=f"{height + 1:064x}", balances=balances,
                     issued=issued, rewards=list(map(str, rewards)), burned=str(count), gross=str(gross),
                     outstanding=str(gross - count), participation=["absent" if offline else "commit"] + ["commit"] * 3,
                     transactions={4: self.txids[:1], 6: self.txids[1:]}.get(height, []))
        return json.dumps(proof).encode()

    def test_scenario_and_evidence(self):
        result = self.lab.exercise()
        self.launch.assert_called_once_with(self.stack)
        self.assertEqual(result["stopped_slot"], 0)
        self.assertEqual(result["resumed_vote_height"], 13)
        self.assertEqual([p["tx_hash"] for p in result["payments"]], self.txids)
        self.assertEqual([call.args[0] for call in self.control.call_args_list], ["stop", "start"])
        for i in range(5):
            self.assertEqual((self.lab.evidence / f"node{i}.json").read_bytes(), self.report(i, result["height"]))
        self.assertEqual(len(json.loads((self.lab.evidence / "outage.json").read_text())), 2)
        for path in self.lab.evidence.iterdir():
            self.assertEqual(path.suffix, ".json")
            self.assertNotIn("never export this", path.read_text())

    def reject_change(self, change, message):
        def altered(node, height):
            report = json.loads(self.report(node, height))
            change(report, node, height)
            return json.dumps(report).encode()
        self.lab.report = altered
        with self.assertRaisesRegex((ValueError, RuntimeError), message):
            self.lab.exercise()

    def test_wrong_receipt(self):
        self.reject_change(lambda r, i, h: r.update(transactions=self.txids[1:]) if h == 4 else None,
                           "transaction history")

    def test_successor_mismatch(self):
        self.reject_change(lambda r, i, h: r.update(successor_hash="ff" * 32) if h == 9 else None,
                           "inconsistent outage history")

    def test_wrong_results(self):
        self.reject_change(lambda r, i, h: r.update(results_hash="ff" * 32), "transaction results")

    def test_wrong_recipient(self):
        def change(report, node, height):
            balances = report["balances"]
            balances["ff" * 32] = balances.pop(self.destinations[0])
        self.reject_change(change, "owner balances")

    def test_stopped_validator_voted(self):
        self.reject_change(lambda r, i, h: r.update(participation=["commit"] * 4), "stopped validator voted")

    def test_offline_payout_even_when_supply_balances(self):
        def change(report, node, height):
            if height == 10:
                report["rewards"][:2] = ["91", "99"]
                report["balances"][self.owners[0].hex()] = "81"
                report["balances"][self.owners[1].hex()] = "99"
        self.reject_change(change, "offline payout")

    def test_unequal_payout_with_balanced_supply(self):
        def change(report, node, height):
            if height == 10:
                report["rewards"][1:3] = ["99", "101"]
                report["balances"][self.owners[1].hex()] = "99"
                report["balances"][self.owners[2].hex()] = "101"
        self.reject_change(change, "unequal or negative online rewards")

    def test_rejoin_without_commit(self):
        self.reject_change(lambda r, i, h: r.update(participation=["absent"] + ["commit"] * 3),
                           "did not resume voting")

    def test_one_different_replica(self):
        self.reject_change(lambda r, i, h: r.update(successor_hash="12" * 32) if i == 3 else None,
                           "five authenticated reports differ")


if __name__ == "__main__":
    unittest.main()
