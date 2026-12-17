import hashlib
import json
import unittest
from unittest.mock import call, patch

from qnr2_checkpoint import check_money, cleanup, compare


class CheckpointTest(unittest.TestCase):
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
