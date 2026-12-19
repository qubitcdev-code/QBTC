import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import call, patch

from qnr2_checkpoint import check_money, cleanup, compare, inspect_export


class CheckpointTest(unittest.TestCase):
    def test_read_only_inspection_uses_public_inputs_and_execution_height(self):
        with tempfile.TemporaryDirectory() as work:
            manifest, path = Path(work) / "manifest.bin", Path(work) / "full"
            manifest.write_bytes(b"public")
            path.write_bytes(b"snapshot")
            pin = hashlib.sha256(manifest.read_bytes()).hexdigest()
            archive = dict(height=13, tip=18, snapshot_bytes=8, sha256=hashlib.sha256(path.read_bytes()).hexdigest(),
                           tip_rewards_atoms=["17"] * 4)
            report = dict(height=13, transfers=50, claims=0, chain="test", app_hash="a", results_hash="b",
                          live="93", burned="3", gross="104", unclaimed="8", fees=["1"] * 4,
                          subsidies=["1"] * 4, issued=["100", "0", "4", "0", "0", "0"], redeemed=["0"] * 4)
            seen = dict(chain_id="test", height=13, successor_height=14, app_hash="a", results_hash="b",
                        manifest_sha256=pin, snapshot_sha256=archive["sha256"], snapshot_version=1, snapshot_bytes=8,
                        max_snapshot_bytes=33554432, remaining_bytes=33554424, live_coins=50, max_live_coins=262143,
                        remaining_live_coins=262093, permanent_ids=100, records=151, gross_atoms="104", live_atoms="93",
                        burned_atoms="3", unclaimed_atoms="8", rewards_atoms=["1"] * 4, fees_atoms=report["fees"],
                        issued_atoms=report["issued"], redeemed_atoms=report["redeemed"])
            args = ("image", "label", manifest, pin, path, archive, report)
            with patch("qnr2_checkpoint.docker", return_value=json.dumps(seen)) as command:
                self.assertEqual(inspect_export(*args), seen)
                cmd = command.call_args.args
                for arg in ("--network=none", "--read-only", "TMPDIR=/missing", "inspect-snapshot"):
                    self.assertIn(arg, cmd)
                self.assertNotIn("--tmpfs", cmd)
                self.assertEqual([cmd[i + 1] for i, v in enumerate(cmd) if v == "-v"],
                                 [f"{manifest}:/manifest.bin:ro", f"{path}:/checkpoint:ro"])
                self.assertEqual(cmd[cmd.index("--manifest-pin") + 1], pin)
                self.assertEqual(cmd[cmd.index("--snapshot-pin") + 1], archive["sha256"])
                for key in seen:
                    with self.subTest(key=key):
                        command.return_value = json.dumps(dict(seen, **{key: None}))
                        with self.assertRaisesRegex(RuntimeError, "wrong inspection " + key):
                            inspect_export(*args)
                for bad in (dict(seen, snapshot_version=True), dict(seen, height=18),
                            dict(seen, rewards_atoms=archive["tip_rewards_atoms"]),
                            {k: v for k, v in seen.items() if k != "burned_atoms"}, dict(seen, extra=True)):
                    command.return_value = json.dumps(bad)
                    with self.assertRaisesRegex(RuntimeError, "wrong inspection"):
                        inspect_export(*args)
                command.return_value = json.dumps(seen)
                path.write_bytes(b"modified")
                with self.assertRaisesRegex(RuntimeError, "changed inspection inputs"):
                    inspect_export(*args)

    def test_cleanup_includes_timed_out_one_shot(self):
        with patch("qnr2_checkpoint.docker", return_value="node\nworker") as command:
            cleanup("image", "network", "qbtc.qnr2.checkpoint=unique")
        self.assertEqual(command.call_args_list, [
            call("ps", "-aq", "--filter", "label=qbtc.qnr2.checkpoint=unique"),
            call("rm", "-f", "node"), call("rm", "-f", "worker"),
            call("network", "rm", "network"), call("image", "rm", "image")])

    def test_compare_uses_local_tip_and_exported_base(self):
        base = dict(height=13, app_hash="A", results_hash="B", sha256="C", snapshot_bytes=32,
                    chain_id="lab", tip=15, tip_app_hash="D", tip_balances_sha256="E", tip_live_atoms="50",
                    tip_gross_atoms="73", tip_burned_atoms="3", tip_fees_atoms=["2"] * 4,
                    tip_redeemed_atoms=["0"] * 4, tip_rewards_atoms=["3"] * 4)
        remote = dict(base, tip=16, tip_app_hash="tip16")
        journal = dict(base, sha256="other certificate", snapshot_bytes=33)
        compare(remote, base, journal)
        for field in base:
            with self.subTest(field=field), self.assertRaises(RuntimeError):
                compare(remote, dict(base, **{field: None}), journal)
        stale = dict(base, tip=13)
        with self.assertRaises(RuntimeError):
            compare(stale, stale, stale)

    def test_owner_balances_and_fee_split(self):
        manifest = bytes(44) + b"".join(bytes(1960) + bytes([i]) * 32 for i in range(4))
        report = dict(balances=["0", "5", "2", "3"], live="10", fees=["1"]*4,
                      redeemed=["0"]*4, burned="4")
        amounts = {(bytes([i])*32).hex(): str(n) for i, n in enumerate((0, 5, 2, 3)) if n}
        raw = json.dumps(amounts, sort_keys=True, separators=(",", ":")).encode()
        candidate = dict(tip_balances_sha256=hashlib.sha256(raw).hexdigest(), tip_live_atoms="10",
                         tip_fees_atoms=["1"]*4, tip_redeemed_atoms=["0"]*4, tip_burned_atoms="4")
        check_money(manifest, report, candidate)
        with self.assertRaises(RuntimeError):
            check_money(manifest, dict(report, balances=["0", "2", "5", "3"]), candidate)
        with self.assertRaises(RuntimeError):
            check_money(manifest, report, dict(candidate, tip_fees_atoms=["0", "2", "1", "1"]))


if __name__ == "__main__":
    unittest.main()
