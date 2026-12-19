import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import call, patch

from qnr2_checkpoint import check_money, check_window, cleanup, compare, compare_formats, inspect_export, measure_window


class CheckpointTest(unittest.TestCase):
    def test_window_checks_every_row_and_the_selected_exports(self):
        rows = []
        for h, ids in [(3, 50), (4, 52), (5, 53)]:
            rows.append(dict(height=h, app_hash=f"app{h}", results_hash=f"results{h}",
                             permanent_ids=ids, live_coins=50, records=ids + 51,
                             certificate_bytes=13908, journal_bytes=224, required_bytes=19417 + 34 * ids,
                             fits_bytes=True, fits_coins=True, snapshot_version=1))
        exports = [dict(chain_id="test", height=r["height"], app_hash=r["app_hash"],
                        results_hash=r["results_hash"], tip=6, snapshot_bytes=r["required_bytes"])
                   for r in (rows[0], rows[-1])]
        window = dict(manifest_sha256="pin", chain_id="test", tip=6, latest_fitting_height=5,
                      max_snapshot_bytes=33554432, max_live_coins=262143, rows=rows)
        args = ("pin", 3, [4, 4, 5], exports)
        check_window(window, *args)
        for name, value in [("rows", rows[::-1]), ("max_live_coins", 262144), ("manifest_sha256", "wrong"),
                            ("latest_fitting_height", None), ("tip", 7), ("max_permanent_ids", 2097152),
                            ("rows", [dict(rows[0], fits_ids=True), *rows[1:]])]:
            with self.subTest(name=name), self.assertRaises(RuntimeError):
                check_window({**window, name: value}, *args)
        for key in ("records", "journal_bytes", "certificate_bytes", "live_coins", "fits_coins",
                    "fits_bytes", "required_bytes", "snapshot_version", "permanent_ids"):
            with self.subTest(key=key), self.assertRaises(RuntimeError):
                check_window(dict(window, rows=[rows[0], {**rows[1], key: 0}, rows[2]]), *args)
        for key in ("app_hash", "results_hash", "snapshot_bytes"):
            with self.subTest(key=key), self.assertRaises(RuntimeError):
                check_window(window, *args[:-1], [exports[0], {**exports[1], key: 0}])

    def test_paged_window_checks_id_budget_and_compact_encoding(self):
        row = dict(height=3, app_hash="h", results_hash="r", live_coins=50, permanent_ids=50, records=101,
                   certificate_bytes=13908, journal_bytes=224, required_bytes=21025, snapshot_version=3,
                   fits_bytes=True, fits_coins=True, fits_ids=True)
        window = dict(manifest_sha256="pin", chain_id="test", tip=4, latest_fitting_height=3, rows=[row],
                      max_snapshot_bytes=96 << 20, max_live_coins=262143, max_permanent_ids=2097152)
        export = dict(chain_id="test", tip=4, height=3, app_hash="h", results_hash="r", snapshot_bytes=21025)
        args = ("pin", 3, [], [export])
        check_window(window, *args, paged=True)
        for change in (dict(max_permanent_ids=2097151), dict(max_snapshot_bytes=32 << 20),
                       dict(rows=[dict(row, fits_ids=False)]), dict(rows=[dict(row, snapshot_version=1)]),
                       dict(rows=[dict(row, required_bytes=21117)])):
            with self.subTest(change=change), self.assertRaises(RuntimeError):
                check_window(dict(window, **change), *args, paged=True)
        with tempfile.TemporaryDirectory() as work:
            home = Path(work) / "home"
            for folder in ("config", "data/state.db", "data/blockstore.db", "validator"):
                (home / folder).mkdir(parents=True)
            for file in ("config/genesis.json", "qnr2.json", "data/qnr2-base.db", "data/qnr2.db"):
                (home / file).write_bytes(b"fixture")

            def staged(*command):
                self.assertIn("snapshot-window", command)
                self.assertIn("--network=none", command)
                self.assertEqual(command.count("--paged"), 1)
                self.assertEqual(command[command.index("--source-pin") + 1], "base")
                self.assertEqual(command.count("-v"), 1)
                mounted = Path(command[command.index("-v") + 1].removesuffix(":/home"))
                self.assertTrue((mounted / "data/qnr2-base.db").exists())
                self.assertFalse((mounted / "data/qnr2.db").exists())
                self.assertFalse((mounted / "validator").exists())
                return json.dumps(window)

            with patch("qnr2_checkpoint.docker", side_effect=staged):
                self.assertEqual(measure_window("image", [], home, *args, source="base", paged=True), window)

    def test_paged_file_preserves_default_fields_and_every_id(self):
        row = dict(chain_id="test", height=13, app_hash="a", results_hash="b")
        ids = [n.to_bytes(32, "big") for n in range(100)]
        body = b"same execution"
        v1 = b"QNR2/SNAPSHOT/1\0" + body + b"".join(b"I" + i + b"\x01" for i in ids)
        v3 = (b"QNR2/SNAPSHOT/3\0" + (24 + len(body)).to_bytes(4, "little") +
              (100).to_bytes(4, "little") + body + b"".join(ids))
        compare_formats(row, row, v1, v3)
        for field in row:
            with self.subTest(field=field), self.assertRaises(RuntimeError):
                compare_formats(row, dict(row, **{field: None}), v1, v3)
        for offset in (14, 16, 20, 24, len(v3) - 1):
            bad = bytearray(v3)
            bad[offset] ^= 1
            with self.subTest(offset=offset), self.assertRaises(RuntimeError):
                compare_formats(row, row, v1, bytes(bad))
        with self.assertRaises(RuntimeError):
            compare_formats(row, row, v3, v3)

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
                paged = dict(seen, snapshot_version=3, max_snapshot_bytes=96 << 20, remaining_bytes=(96 << 20) - 8,
                             max_permanent_ids=2097152, remaining_permanent_ids=2097052, id_pages=1)
                command.return_value = json.dumps(paged)
                self.assertEqual(inspect_export(*args, paged=True), paged)
                self.assertNotIn("--paged", command.call_args.args)
                with self.assertRaisesRegex(RuntimeError, "wrong inspection fields"):
                    inspect_export(*args)
                for key in ("remaining_permanent_ids", "max_permanent_ids", "id_pages", "remaining_bytes"):
                    command.return_value = json.dumps(dict(paged, **{key: 0}))
                    with self.subTest(key=key), self.assertRaisesRegex(RuntimeError, "wrong inspection " + key):
                        inspect_export(*args, paged=True)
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
