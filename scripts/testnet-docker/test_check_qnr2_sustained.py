"""Check sustained transfer arithmetic and threshold boundaries offline."""

import base64
from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest

from check_qnr2_sustained import check, check_cold, check_inventory, Lanes, slowest_minute, windows


class Acceptance(unittest.TestCase):
    def setUp(self):
        self.receipts = []
        for i in range(33_000):
            sent = i * 1_000_000 // 110
            self.receipts.append(dict(SentUS=sent, IncludedUS=sent + 500_000,
                                      ConfirmedUS=sent + 1_000_000, Status="admitted"))

    def test_exact_drain_threshold(self):
        samples = windows(self.receipts, 300, 330_000_000)
        self.assertEqual([r["confirmed"] for r in samples], [6490] + [6600] * 4)
        self.assertEqual([r["outstanding"] for r in samples], [110] * 5)
        # Rounding the average to three decimal places would hide this miss.
        with self.assertRaisesRegex(ValueError, "drain"):
            windows(self.receipts, 300, 330_000_001)

    def test_rolling_minimum(self):
        # The two fixed minutes each have two confirmations, while a
        # one-microsecond shift excludes the first pair at the same instant.
        events = [{"ConfirmedUS": n} for n in (0, 0, 60_000_001, 60_000_001)]
        self.assertEqual(slowest_minute(events, 120),
                         dict(start_us=1, end_us=60_000_001, confirmed=0, confirmed_tps=0))
        self.assertEqual(slowest_minute(events, 60)["confirmed"], 2)
        # An event entering at the right and one leaving at the left
        # simultaneously must be counted as a single window transition.
        same = [{"ConfirmedUS": n} for n in (0, 60_000_000, 120_000_000)]
        self.assertEqual(slowest_minute(same, 120)["confirmed"], 1)
        self.assertEqual(slowest_minute(self.receipts, 300)["confirmed"], 6490)
        with self.assertRaises(ValueError):
            slowest_minute(events, 30)

    def test_each_minute(self):
        # The aggregate exceeds 100 TPS even if a minute misses the target.
        for row in self.receipts[6000:6490]:
            row["ConfirmedUS"] = 60_000_000
        self.assertEqual(windows(self.receipts, 300, 302_000_000)[0]["confirmed"], 6000)
        self.receipts[5999]["ConfirmedUS"] = 60_000_000
        with self.assertRaisesRegex(ValueError, "5999"):
            windows(self.receipts, 300, 302_000_000)

    def test_offer_constraints(self):
        last = self.receipts[-1]
        for change in (dict(SentUS=300_000_000), dict(Status="unknown"), dict(Status="rejected")):
            with self.subTest(change=change), self.assertRaises(ValueError):
                windows(self.receipts[:-1] + [dict(last, **change)], 300, 302_000_000)
        with self.assertRaises(ValueError):
            windows(self.receipts[:3300], 300, 302_000_000)


class Rotation(unittest.TestCase):
    def test_invalid_parent(self):
        net = bytes(32)
        owners = [bytes([i]) * 32 for i in range(4)]
        parent = dict(Index=7, Height=12, ConfirmedUS=170)
        child = dict(Index=1031, Height=14, SentUS=170)
        with self.assertRaisesRegex(ValueError, "predecessor"):
            Lanes().spend(child, net, owners)
        for change in (dict(Height=13), dict(SentUS=169), dict(Index=2055)):
            lanes = Lanes()
            lanes.spend(parent, net, owners)
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, "confirmation"):
                lanes.spend(dict(child, **change), net, owners)

    def test_smoke_accounting_and_late_ack(self):
        with tempfile.TemporaryDirectory() as root:
            d = Path(root)
            owners = [bytes([i + 1]) * 32 for i in range(4)]
            one = (1).to_bytes(8, "little")
            total = 10**20
            value = total // 1024
            grant = b"\0" + value.to_bytes(16, "little") + owners[0] + one
            validators = b"".join(bytes(1952) + one + owner for owner in owners)
            manifest = b"QNR2" + bytes(40) + validators + (1024).to_bytes(4, "little") + grant * 1024
            (d / "manifest.bin").write_bytes(manifest)
            net = sha256(b"QBTC/QNR2/network\0" + manifest).digest()
            chain = "qnr2-" + base64.urlsafe_b64encode(net).decode().rstrip("=")
            init = [sha256(b"QBTC/QNR2/grant\0" + net + i.to_bytes(4, "little")).digest()
                    for i in range(1024)]
            amounts = [value] * 1024
            balances = [total, 0, 0, 0]
            charged = 0
            with (d / "blocks.jsonl").open("w") as archive, (d / "transactions.jsonl").open("w") as receipts:
                for h in range(1, 32):
                    txs = []
                    for i in range(max(0, (h-2)*110), (h-1)*110):
                        step, lane = divmod(i, 1024)
                        fee = 8 << (i % 3)
                        target = (lane % 3 + step + 1) % 4
                        src = 0 if step == 0 else (target - 1) % 4
                        balances[src] -= amounts[lane]
                        amounts[lane] -= fee
                        balances[target] += amounts[lane]
                        charged += fee
                        body = (b"QNR2\x02\0" + net + b"\x01\0" + init[lane] + bytes(4) + b"\x01\0" +
                                amounts[lane].to_bytes(16, "little") + b"\x01" + owners[target])
                        init[lane] = sha256(b"QBTC/QNR2/tx\0" + body).digest()
                        raw = body + bytes(5261)
                        txs.append(base64.b64encode(raw).decode())
                        sent = i * 1_000_000 // 110
                        row = dict(Index=i, Height=h, Fee=fee, SentUS=sent,
                                   AckUS=sent+100 if i < 3299 else 31_500_000,
                                   Status="admitted", IncludedUS=(h-1)*1_000_000, ConfirmedUS=h*1_000_000,
                                   Hash=sha256(raw).hexdigest())
                        print(json.dumps(row), file=receipts)
                    votes = [] if h == 1 else [{"block_id_flag": 2}] * 4
                    header = dict(height=str(h), chain_id=chain, time="1970-01-01T00:00:00Z")
                    block = dict(header=header, data={"txs": txs}, last_commit={"signatures": votes})
                    print(json.dumps({"Block": block}), file=archive)
            report = dict(chain=chain, height=31, transfers=3300, claims=0, redeemed=["0"] * 4,
                          balances=list(map(str, balances)), subsidies=["0"] * 4, fees=[str(charged//8)] * 4,
                          issued=[str(total)] + ["0"] * 5, gross=str(total), live=str(total - charged),
                          burned=str(charged//2), unclaimed=str(charged//2), app_hash="a" * 64)
            (d / "report.json").write_text(json.dumps(report))
            (d / "benchmark.json").write_text(json.dumps(dict(seconds=30, rate=110, elapsed_us=31_500_000)))
            result = check(d, 30)
            self.assertEqual(result["fees"], 61600)
            self.assertEqual(result["confirmed"], 3300)
            self.assertEqual(result["confirmed_in_window"], 3080)
            self.assertFalse(result["sustained_100_tps"])
            with self.assertRaisesRegex(ValueError, "profile"):
                check(d, 300)


class CompactInventory(unittest.TestCase):
    def test_no_storage_downgrade(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            ready = dict(kind="ready", compact_validators=True, cold_restart=True)
            (path / "events.jsonl").write_text(json.dumps(ready)+"\n")
            for compact in (False, True):
                with self.assertRaisesRegex(ValueError, "storage profile mismatch"):
                    check(path, 300, compact=compact)

    def test_cold_audit(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            root = "f" * 64
            report = dict(height=99, app_hash=root)

            def store(node, tip, size):
                base = 33 if node < 4 else 1
                sizes = dict.fromkeys(("state.db", "qnr2.db", "blockstore.db"), 4096)
                sizes["cs.wal"] = size
                if node == 4:
                    sizes["tx_index.db"] = 4096
                return dict(bytes=sizes, base=base, tip=tip, hashes=[f"{h:064x}" for h in range(base, tip+1)])

            original = [store(i, 102, 8192) for i in range(5)]
            (path / "compact.json").write_text(json.dumps(original))
            fresh = [store(i, 105 + i % 2, 4096) for i in range(5)]
            events = [dict(kind="ready", cold_restart=True)]
            events += [dict(kind="cold_replica", node=i,
                            result=f"durable={s['tip']} verified=99 root={root}") for i, s in enumerate(fresh)]
            tail = dict(before={"wal.000": 3000, "wal.001": 3000}, after={"wal.001": 3000},
                        before_sha256={"wal.000": "a"*64, "wal.001": "b"*64},
                        after_sha256={"wal.001": "b"*64})
            cold = dict(stores=fresh, elapsed_ns=50_000_000_000, heights=[105]*5,
                        tails=[dict(tail) for _ in range(4)])

            def verify():
                (path / "cold.json").write_text(json.dumps(cold))
                (path / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
                return check_cold(path, report)

            summary = verify()
            self.assertEqual(summary["stores"][2]["sealed_bytes_removed"], 3000)
            self.assertEqual(summary["stores"][3]["wal_bytes_saved"], 4096)
            for obj, key, value, error in (
                    (cold, "elapsed_ns", 600_000_000_001, "cold progress"),
                    (cold, "heights", [104]*5, "cold progress"),
                    (cold, "tails", [tail]*3, "incomplete cold"),
                    (cold["tails"][0], "after_sha256", {"wal.001": "c"*64}, "modified WAL"),
                    (fresh[0]["bytes"], "cs.wal", 8192, "WAL reduction"),
                    (events[3], "result", events[3]["result"].replace(root, "b"*64), "reopened ledger"),
                    (events[3], "node", 3, "reopened ledger"),
                    (fresh[1]["hashes"], -1, "0"*64, "local block hash disagreement")):
                old, obj[key] = obj[key], value
                with self.subTest(key=key), self.assertRaisesRegex((RuntimeError, ValueError), error):
                    verify()
                obj[key] = old

    def test_linked_inventory(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            signed = [f"{i:064x}" for i in range(1, 103)]
            blocks = [dict(Commit=dict(height=str(i), block_id=dict(hash=h)))
                      for i, h in enumerate(signed, 1)]
            (path / "blocks.jsonl").write_text("".join(json.dumps(d)+"\n" for d in blocks[:99]))
            (path / "node4.json").write_text(json.dumps(blocks[99]))
            root = "a"*64
            report = dict(height=99, app_hash=root)
            events = [dict(kind="ready", compact_validators=True)]
            stores = []
            for i in range(5):
                base = 33 if i < 4 else 1
                sizes = dict.fromkeys(("state.db", "qnr2.db", "cs.wal", "blockstore.db"), 4096)
                if i == 4:
                    sizes["tx_index.db"] = 4096
                stores.append(dict(bytes=sizes, base=base, tip=102, hashes=signed[base-1:]))
                events.append(dict(kind="replica", node=i, result=f"durable=102 verified=99 root={root}"))

            def verify():
                (path / "compact.json").write_text(json.dumps(stores))
                (path / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
                return check_inventory(path, report)

            self.assertEqual([s["count"] for s in verify()], [70]*4 + [102])
            for key, bad in (("state.db", True), ("extra", -5)):
                previous = stores[0]["bytes"].copy()
                stores[0]["bytes"][key] = bad
                with self.assertRaisesRegex(RuntimeError, "invalid store allocation"):
                    verify()
                stores[0]["bytes"] = previous
            stores[4]["base"] = True
            with self.assertRaisesRegex(RuntimeError, "invalid inventory bounds"):
                verify()
            stores[4]["base"] = 1
            events[0]["compact_validators"] = False
            with self.assertRaises(ValueError):
                verify()
            events[0]["compact_validators"] = True
            original = events[-1]["result"]
            events[-1]["result"] = original.replace("102", "103")
            with self.assertRaises(ValueError):
                verify()
            events[-1]["result"] = original
            stores[2]["hashes"][101-33] = "0"*64
            with self.assertRaisesRegex(RuntimeError, "local block hash disagreement"):
                verify()
            stores[2]["hashes"][101-33] = "bad"
            with self.assertRaisesRegex(RuntimeError, "invalid local block hash"):
                verify()
            stores[2]["hashes"][101-33] = signed[100]
            stores[2]["hashes"][100-33] = "0"*64
            with self.assertRaisesRegex(RuntimeError, "block hash mismatch"):
                verify()


if __name__ == "__main__":
    unittest.main()
