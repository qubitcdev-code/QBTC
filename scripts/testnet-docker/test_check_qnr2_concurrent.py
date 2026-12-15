#!/usr/bin/env python3
"""Exercise the independent benchmark oracle with synthetic, unsigned observations."""
import base64
from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest

import check_qnr2_concurrent as checker


def receipts():
    for i in range(50):
        sent = 100_000 * i + 500
        if i < 40:
            h, inclusion, confirmation = 2, 4_000_000, 4_600_000
        elif i < 49:
            h, inclusion, confirmation = 3, 4_850_000, 5_000_000
        else:
            h, inclusion, confirmation = 4, 5_000_000, 6_000_000
        yield dict(Index=i, Height=h, Fee=(8, 16, 32)[i % 3], SentUS=sent, AckUS=sent + 100,
                   Status="admitted", IncludedUS=inclusion, ConfirmedUS=confirmation)


class Timing(unittest.TestCase):
    def test_window_boundary(self):
        rows = list(receipts())
        rows[0].update(Status="unknown", AckUS=5_550_000)
        result = checker.timings(rows, 10, 5, 6_000_000)
        self.assertEqual(result["acknowledgements"], {"admitted": 49, "unknown": 1, "rejected": 0})
        self.assertEqual(result["schedule_slip_ms"]["p95"], 0.5)
        self.assertEqual(result["not_included_at_end"], 1)
        self.assertEqual(result["awaiting_successor_at_end"], 9)
        self.assertEqual(result["confirmed_tps_in_window"], 8)
        self.assertEqual(result["confirmed_tps_with_drain"], 8.333)
        self.assertEqual(result["latency"]["32"]["confirmation_ms"]["count"], 16)
        rows[-1].update(SentUS=5_000_000, AckUS=5_000_500)
        result = checker.timings(rows, 10, 5, 6_000_000)
        self.assertEqual(result["sent_after_window"], 1)
        self.assertEqual(result["not_included_at_end"], 0)

    def test_impossible_observations(self):
        for change in (dict(Index=3), dict(SentUS=99_999), dict(AckUS=100_499), dict(AckUS=6_000_001),
                       dict(IncludedUS=100_499), dict(IncludedUS=4_600_001), dict(ConfirmedUS=5_100_000),
                       dict(ConfirmedUS=6_000_001), dict(Status="rejected"), dict(Status="mismatch"),
                       dict(SentUS=100_500.1), dict(Height=1)):
            with self.subTest(change=change), self.assertRaises(ValueError):
                rows = list(receipts())
                rows[1].update(change)
                checker.timings(rows, 10, 5, 6_000_000)


class Archive(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)
        owners = [bytes([i + 1]) * 32 for i in range(4)]
        one = (1).to_bytes(8, "little")
        amount = 2 * 10**18
        validators = b"".join(bytes(1952) + one + owner for owner in owners)
        grant = b"\x00" + amount.to_bytes(16, "little") + owners[0] + one
        manifest = b"QNR2" + bytes(40) + validators + (50).to_bytes(4, "little") + grant * 50
        (self.directory / "manifest.bin").write_bytes(manifest)
        net = sha256(b"QBTC/QNR2/network\0" + manifest).digest()
        chain = "qnr2-" + base64.urlsafe_b64encode(net).decode().rstrip("=")
        self.blocks = []
        for h in range(1, 5):
            votes = [] if h == 1 else [{"block_id_flag": 2}] * 4
            header = dict(height=str(h), chain_id=chain, time="1970-01-01T00:00:00Z")
            self.blocks.append({"Block": dict(header=header, data={"txs": []}, last_commit={"signatures": votes})})
        self.rows = list(receipts())
        for row in self.rows:
            i = row["Index"]
            point = sha256(b"QBTC/QNR2/grant\0" + net + i.to_bytes(4, "little")).digest()
            tx = (b"QNR2\x02\0" + net + b"\x01\0" + point + bytes(4) + b"\x01\0" +
                  (amount - row["Fee"]).to_bytes(16, "little") + b"\x01" + owners[i % 3 + 1] + bytes(5261))
            row["Hash"] = sha256(tx).hexdigest()
            self.blocks[row["Height"] - 1]["Block"]["data"]["txs"].append(base64.b64encode(tx).decode())
        balances = [0, 17 * (amount - 8), 17 * (amount - 16), 16 * (amount - 32)]
        self.report = dict(chain=chain, height=4, transfers=50, claims=0, redeemed=["0"] * 4,
                           balances=list(map(str, balances)), subsidies=["0"] * 4, fees=["115"] * 4,
                           issued=[str(10**20)] + ["0"] * 5, gross=str(10**20), live=str(10**20 - 920),
                           burned="460", unclaimed="460", app_hash="a" * 64)
        (self.directory / "benchmark.json").write_text(json.dumps(dict(rate=10, seconds=5, elapsed_us=6_000_000)))

    def check(self):
        (self.directory / "report.json").write_text(json.dumps(self.report))
        for name, rows in (("blocks", self.blocks), ("transactions", self.rows)):
            (self.directory / (name + ".jsonl")).write_text("".join(json.dumps(r) + "\n" for r in rows))
        return checker.check(self.directory)

    def test_accounting(self):
        result = self.check()
        self.assertEqual((result["confirmed"], result["peak_block"], result["fees"]), (50, 40, 920))
        self.report["fees"] = ["114", "116", "115", "115"]
        with self.assertRaisesRegex(ValueError, "allocation"):
            self.check()

    def test_accounting_types(self):
        self.report["burned"] = 460.5
        with self.assertRaisesRegex(ValueError, "accounting"):
            self.check()

    def test_grant_remainder(self):
        for count in (300, 1500, 3000):
            quotient, remainder = divmod(10**20, count)
            for index, expected in ((count - 2, quotient), (count - 1, quotient + remainder)):
                grant, _, _, amount, _ = checker.transaction(index, count, bytes(32), [bytes(32)] * 4)
                self.assertEqual(amount, expected)
                self.assertEqual(int.from_bytes(grant[1:17], "little"), expected)

    def test_duplicate_spend(self):
        txs = self.blocks[1]["Block"]["data"]["txs"]
        txs[1] = txs[0]
        with self.assertRaisesRegex(ValueError, "duplicate"):
            self.check()

    def test_swapped_receipts(self):
        a, b = self.rows[0], self.rows[3]
        a["Hash"], b["Hash"] = b["Hash"], a["Hash"]
        with self.assertRaisesRegex(ValueError, "spend"):
            self.check()

    def test_archive_order(self):
        for index, value in ((1, 3_999_999), (40, 4_599_999)):
            with self.subTest(index=index), self.assertRaisesRegex(ValueError, "inclusion"):
                self.rows = [dict(r, IncludedUS=base["IncludedUS"]) for r, base in zip(self.rows, receipts())]
                self.rows[index]["IncludedUS"] = value
                self.check()


if __name__ == "__main__":
    unittest.main()
