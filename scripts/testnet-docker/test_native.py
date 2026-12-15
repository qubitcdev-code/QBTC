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
        self.verified = []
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
        if args[1] in ("report", "verify"):
            height = args[args.index("--height") + 1]
            archive = args[args.index("--archive") + 1]
            if args[1] == "report":
                endpoint = args[args.index("--rpc") + 1]
                node = self.lab.addresses.index(endpoint.removeprefix("http://"))
                raw = self.lab.report(node, height)
                with archive.open("xb") as f:
                    f.write(raw)
                return raw
            self.assertNotIn("--rpc", args)
            self.assertNotIn("--docker-subnet", args)
            self.assertEqual(args[args.index("--genesis") + 1], self.lab.genesis)
            self.assertEqual(json.loads(archive.read_bytes())["height"], height)
            at = args[args.index("--at") + 1] if "--at" in args else None
            self.verified.append((archive.name, at))
            if at:
                self.assertEqual(archive.name, f"node4-{height}.qnr1")
                return self.report(4, at)
            return archive.read_bytes()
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
            if path.is_dir():
                self.assertEqual(path.name, "archives")
                continue
            self.assertEqual(path.suffix, ".json")
            self.assertNotIn("never export this", path.read_text())

    def prepared(self):
        result = self.lab.exercise()
        self.evidence = self.lab.evidence
        self.archive = self.evidence / "archives"
        native.save(self.evidence / "result.json", result)
        self.control.reset_mock()
        return result

    def verify(self, pin=None, height=14):
        return native.verify_evidence(self.lab.binary, self.evidence, pin or self.lab.genesis_sha256, height)

    def test_offline_replay_and_final_chain(self):
        result = self.prepared()
        self.assertEqual(self.verify(), 10)
        self.control.assert_not_called()
        self.assertEqual({name for name, at in self.verified if not at}, set(result["archives"]))
        self.assertEqual([at for _, at in self.verified if at], [4, 6, 9, 10, 11])
        self.assertEqual({f"node{i}-14.qnr1" for i in range(5)},
                         {n for n in result["archives"] if n.endswith("-14.qnr1")})

    def test_verify_command_has_no_live_dependencies(self):
        self.prepared()
        self.lab.binary.write_bytes(b"fake")
        args = ["native.py", "--binary", str(self.lab.binary), "--verify-evidence", str(self.evidence),
                "--genesis-sha256", self.lab.genesis_sha256, "--height", "14"]
        with patch("sys.argv", args), patch.object(native.signal, "signal"), patch.object(native.os, "umask"):
            native.main()
        self.assertEqual(len(self.verified), 15)
        self.control.assert_not_called()

    def test_failure_after_cleanup_does_not_publish_result(self):
        self.lab.binary.write_bytes(b"fake")
        evidence = self.root / "new"
        revision = "1" * 40
        args = ["native.py", "--binary", str(self.lab.binary), "--evidence", str(evidence),
                "--subnet", str(self.lab.network), "--revision", revision]

        def reject(binary, directory, pin, height, result):
            self.assertFalse(lab.work.exists())
            self.assertFalse((directory / "result.json").exists())
            raise ValueError("offline rejection")

        with ExitStack() as stack:
            stack.enter_context(patch("sys.argv", args))
            stack.enter_context(patch.object(native.signal, "signal"))
            stack.enter_context(patch.object(native.os, "umask"))
            stack.enter_context(patch.object(native, "run", return_value=revision.encode()))
            stack.enter_context(patch.object(native, "verify_evidence", reject))
            mock = stack.enter_context(patch.object(native, "Rehearsal"))
            lab = mock.return_value
            lab.execute.return_value = {"height": 14}

            def build(binary, subnet, work, directory):
                lab.work = work
                return lab

            mock.side_effect = build
            with self.assertRaisesRegex(ValueError, "offline rejection"):
                native.main()
        lab.execute.assert_called_once_with()
        self.assertFalse((evidence / "result.json").exists())

    def test_untrusted_pins(self):
        self.prepared()
        with self.assertRaisesRegex(ValueError, "genesis digest"):
            self.verify(pin="00" * 32)
        with self.assertRaisesRegex(ValueError, "final height"):
            self.verify(height=13)
        self.assertFalse(self.verified)

    def test_missing_or_changed_archive(self):
        self.prepared()
        path = self.archive / "node2-14.qnr1"
        path.write_bytes(b"changed")
        with self.assertRaisesRegex(ValueError, "damaged archive"):
            self.verify()
        path.unlink()
        with self.assertRaisesRegex(ValueError, "regular file"):
            self.verify()

    def test_omitted_checkpoint(self):
        self.prepared()
        path = self.evidence / "outage.json"
        native.save(path, json.loads(path.read_bytes())[1:])
        with self.assertRaisesRegex(ValueError, "incomplete outage"):
            self.verify()

    def test_final_report_must_be_byte_identical(self):
        self.prepared()
        path = self.evidence / "node3.json"
        path.write_bytes(path.read_bytes() + b"\n")
        with self.assertRaisesRegex(ValueError, "final report bytes differ for node3"):
            self.verify()

    def test_normalized_checkpoints_preserve_json_types(self):
        self.prepared()
        self.assertNotEqual(native.canonical({"key": True}), native.canonical({"key": 1}))
        for name in ("grant", "outage-start", "outage", "rejoined"):
            path = self.evidence / (name + ".json")
            path.write_text(json.dumps(json.loads(path.read_bytes()), sort_keys=True, separators=(",", ":")))
        self.assertEqual(self.verify(), 10)
        for name in ("grant", "outage-start", "rejoined"):
            path = self.evidence / (name + ".json")
            original = path.read_bytes()
            report = json.loads(original)
            report["height"] = float(report["height"])
            native.save(path, report)
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, "offline report mismatch"):
                self.verify()
            path.write_bytes(original)

    def test_duplicate_checkpoint_keys(self):
        self.prepared()
        path = self.evidence / "grant.json"
        path.write_bytes(b'{"height":4,' + path.read_bytes()[1:])
        with self.assertRaisesRegex(ValueError, "duplicate evidence field"):
            self.verify()

    def test_wrong_saved_report(self):
        self.prepared()
        path = self.evidence / "reward0.json"
        native.save(path, dict(json.loads(path.read_bytes()), block_hash="ee" * 32))
        with self.assertRaisesRegex(ValueError, "offline report mismatch"):
            self.verify()

    def test_forked_observer_checkpoint(self):
        result = self.prepared()
        path = self.archive / "node4-4.qnr1"
        changed = dict(json.loads(path.read_bytes()), app_hash="ab" * 32)
        native.save(path, changed)
        native.save(self.evidence / "grant.json", changed)
        result["archives"][path.name] = native.digest(path)
        native.save(self.evidence / "result.json", result)
        with self.assertRaisesRegex(ValueError, "differs from final observer history"):
            self.verify()

    def test_omitted_endpoint(self):
        result = self.prepared()
        name = "node1-14.qnr1"
        del result["archives"][name]
        (self.archive / name).unlink()
        native.save(self.evidence / "result.json", result)
        with self.assertRaisesRegex(ValueError, "missing or damaged archive"):
            self.verify()

    def test_relabelled_payment(self):
        result = self.prepared()
        result["payments"][1]["amount"] = "8"
        native.save(self.evidence / "result.json", result)
        with self.assertRaisesRegex(ValueError, "owner balances"):
            self.verify()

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
