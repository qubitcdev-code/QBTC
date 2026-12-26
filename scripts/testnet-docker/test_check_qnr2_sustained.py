"""Check sustained transfer arithmetic and threshold boundaries offline."""

import base64
from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from check_qnr2_sustained import (check, check_cold, check_inventory, check_observations,
                                  check_index_profile, check_index_publication,
                                  diagnostics, Lanes, main, performance, slowest_minute, windows)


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


class LongRun(unittest.TestCase):
    def test_diagnostic_boundaries(self):
        def receipt(t, gap):
            return dict(SentUS=t-gap, AckUS=t-gap+50, IncludedUS=t-100, ConfirmedUS=t)

        # A confirmation on the boundary goes into the next interval.
        values = [receipt(i * 300_000_000, 1000*i) for i in range(1, 7)]
        values += [receipt(999_999, 1500)] * 100
        result = diagnostics(values)
        one = result["windows"][0]
        self.assertEqual((one["seconds"], one["aligned"], one["empty"], one["below_target"]),
                         (1, 1800, 1794, 1799))
        self.assertEqual(one["rolling_minimum"],
                         dict(start_us=1_000_000, end_us=2_000_000, confirmed=0, confirmed_tps=0))
        self.assertEqual(result["windows"][-1]["rolling_minimum"], slowest_minute(values, 1800))
        self.assertEqual(result["confirmed_in_drain"], 1)
        self.assertEqual([r["confirmed"] for r in result["latency"]], [100, 1, 1, 1, 1, 1])
        self.assertEqual([r["confirmation_ms"]["p95"] for r in result["latency"]], [1.5, 1, 2, 3, 4, 5])
        first = result["latency"][0]
        self.assertEqual((first["ack_ms"]["p95"], first["inclusion_ms"]["p95"], first["successor_ms"]["p95"]),
                         (0.05, 1.4, 0.1))
        with self.assertRaisesRegex(ValueError, "long run"):
            check(Path("."), 300, include_diagnostics=True)

    def test_nearest_ranks_and_late_ack(self):
        rows = []
        for i in range(6):
            t = (i * 300 + 1) * 1_000_000
            for j in range(1, 102):
                rows.append(dict(SentUS=t-j*1_000, AckUS=t-j*1_000+10, IncludedUS=t-1, ConfirmedUS=t))
        rows[0]["AckUS"] = rows[0]["ConfirmedUS"] + 99_000
        details = diagnostics(rows)
        self.assertEqual(details["latency"][0]["ack_ms"]["max"], 100)
        for period in details["latency"]:
            stats = period["confirmation_ms"]
            self.assertEqual([stats[k] for k in ("p50", "p95", "p99")], [51, 96, 100])

    def test_continuous_offers(self):
        receipts = []
        for i in range(198_000):
            sent = i * 1_000_000 // 110
            height = 2 + i // 110
            receipts.append(dict(Index=i, Fee=8 << (i % 3), Height=height, Status="admitted", SentUS=sent,
                                 AckUS=sent+100, IncludedUS=(height-1)*1_000_000, ConfirmedUS=height*1_000_000))
        result = performance(receipts, 1800, 1_980_000_000)
        # Keep the original field order for byte comparisons with archived summaries.
        self.assertEqual(list(result).index("lanes"), list(result).index("sustained_100_tps") + 1)
        self.assertEqual(sum(r["Fee"] for r in receipts), 3_696_000)
        self.assertEqual(result["confirmed_tps_with_drain"], 100)
        self.assertEqual(len(result["windows"]), 30)
        self.assertEqual(result["peak_unconfirmed"], 220)
        self.assertNotIn("peak_rpc_overlap", result)
        self.assertEqual(result["slowest_minute"]["confirmed"], 6380)
        self.assertNotIn("diagnostics", result)
        details = diagnostics(receipts)
        self.assertEqual([w["seconds"] for w in details["windows"]], [1, 5, 10, 15, 30, 60])
        self.assertEqual(details["windows"][-1]["rolling_minimum"], result["slowest_minute"])
        self.assertEqual(details["windows"][0]["empty"], 2)
        self.assertEqual(details["confirmed_in_drain"], 220)
        self.assertEqual(sum(v["confirmed"] for v in details["latency"]), result["confirmed_in_window"])
        self.assertEqual(set(result["latency"]), {"8", "16", "32", "all"})
        with self.assertRaisesRegex(ValueError, "drain"):
            windows(receipts, 1800, 1_980_000_001)
        # Delay six blocks across the fixed minute boundary. Every fixed
        # minute still clears the target but a rolling minute reaches 5,940.
        for r in receipts[113*110:119*110]:
            r["ConfirmedUS"] = 121_000_000
        shorter = performance(receipts[:33_000], 300, 302_000_000)
        self.assertTrue(shorter["sustained_100_tps"])
        self.assertEqual(shorter["profile"], "sustained")
        self.assertEqual(shorter["slowest_minute"]["confirmed"], 5940)
        with self.assertRaisesRegex(ValueError, "rolling minute"):
            performance(receipts, 1800, 1_802_000_000)

    def test_host_timeline(self):
        names = [f"run-{i}" for i in range(5)]
        pin = "a" * 64
        reserve = dict(min_free_bytes=3 << 30, min_available_bytes=512 << 20)
        ready = dict(kind="ready", time=0, elapsed=0, duration=1800, rate=110, policy="fifo", manifest_sha256=pin,
                     heights=[3]*5, node_sha256="1"*64, load_sha256="2"*64,
                     nodes=names, free_bytes=24 << 30, available_bytes=2 << 30)
        load = dict(kind="load", time=2, elapsed=2, seconds=1800, rate=110, policy="fifo")

        def stats(t, phase="running"):
            return dict(kind="stats", elapsed=t, phase=phase, free_bytes=3 << 30, available_bytes=512 << 20,
                        usage=[name + " 2% 3MiB / 4GiB" for name in names], rss_kib=[2000]*5,
                        data_bytes=[4096]*5, log_bytes=[200]*5, heights=[int(t)+2]*5)

        active = [stats(t) for t in range(3, 1803, 10)]
        finished = dict(kind="finished", elapsed=1805, observed_seconds=1803, heights=[1807]*5)
        start = dict(kind="cold_start", elapsed=1900, nodes=names)
        events = [ready, stats(1, "before"), load, *active, stats(1804, "after"), finished,
                  dict(kind="shutdown", elapsed=1806, nodes=names)]
        events.extend(dict(kind="replica", elapsed=1807+i) for i in range(5))
        events.extend([start, dict(kind="cold_stopped", elapsed=2050, nodes=names)])
        events.extend(dict(kind="cold_replica", elapsed=2051+i) for i in range(5))
        events.append(dict(kind="limits", elapsed=2056, **reserve))
        def verify(timeline, start=1.9):
            return check_observations(timeline, 1_801_000_000, pin, start)

        self.assertEqual(verify(events)["samples"], 180)
        # 179 in-window observations and even several valid drain samples
        # cannot satisfy the 180-sample minimum. The upper bound is exclusive.
        after = 3 + len(active)
        more = events[:after] + [stats(1801.9), stats(1802), stats(1803)] + events[after:]
        self.assertEqual(verify(more)["samples"], 180)
        with self.assertRaisesRegex(ValueError, "incomplete resource samples"):
            verify(more[:after-1] + more[after:])
        with self.assertRaisesRegex(ValueError, "load start"):
            verify(events, start=2.01)
        for row, key, bad, error in (
                (ready, "manifest_sha256", "b" * 64, "profile"),
                (ready, "load_sha256", "b" * 63, "profile"),
                (load, "time", 7, "load start"),
                (ready, "free_bytes", (24 << 30)-1, "reserve"),
                (ready, "available_bytes", float("inf"), "reserve"),
                (finished, "observed_seconds", 302, "host interval"),
                (finished, "heights", [3]*5, "progress"),
                (ready, "heights", [4, 4, 4, 4, 1], "node heights"),
                (start, "nodes", names[:4], "restart group"),
                (active[3], "available_bytes", (512 << 20)-1, "node sample"),
                (active[3], "free_bytes", float("inf"), "node sample"),
                (active[3], "data_bytes", [4096.0]*5, "invalid resource"),
                (active[3], "log_bytes", [-1]*5, "invalid resource"),
                (active[-1], "phase", "before", "samples"),
                (events[-1], "min_free_bytes", (3 << 30)-1, "reserve")):
            with self.subTest(key=key), patch.dict(row, {key: bad}), self.assertRaisesRegex(ValueError, error):
                verify(events)
        with self.assertRaisesRegex(ValueError, "incomplete long run"):
            verify(events + events)
        for row in active[:12]:
            row["elapsed"] = 3 + (row["elapsed"] - 3) / 2
        with self.assertRaisesRegex(ValueError, "sampling gap"):
            verify(events)

    def test_no_incomplete_or_downgraded_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            (path / "run-status.json").write_text('{"outcome":"incomplete"}')
            with patch("sys.argv", ["checker", "--seconds", "1800", str(path)]), \
                    self.assertRaisesRegex(ValueError, "incomplete benchmark"):
                main()
            (path / "events.jsonl").touch()
            (path / "collected").touch()
            for compact, cold in ((False, False), (True, False), (True, True)):
                with self.assertRaisesRegex(ValueError, "long run"):
                    check(path, 1800, compact=compact, cold=cold)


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
            profile = dict(resident_index=True)
            bench = dict(seconds=30, rate=110, elapsed_us=31_500_000, **profile)
            (d / "benchmark.json").write_text(json.dumps(bench))
            with self.assertRaisesRegex(ValueError, "replay index"):
                check(d, 30)
            with self.assertRaisesRegex(ValueError, "incomplete replica storage"):
                check(d, 30, resident_index=True)
            events = [dict(kind="ready", **profile), dict(kind="load", **profile)]
            events += [dict(kind="replica", node=i, result=f"durable=32 verified=31 root={report['app_hash']}", **profile)
                       for i in range(5)]
            (d / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
            self.assertEqual(check(d, 30, resident_index=True), dict(result, **profile))
            for event in events:
                event["packed_journal"] = True
            (d / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
            with self.assertRaisesRegex(ValueError, "journal"):
                check(d, 30, resident_index=True)
            self.assertEqual(check(d, 30, resident_index=True, packed_journal=True),
                             dict(result, packed_journal=True, **profile))
            storage = dict(resident_index=True, packed_journal=True, height_journal=True)
            with self.assertRaisesRegex(ValueError, "height journal"):
                check(d, 30, **storage)
            for event in events:
                event["height_journal"] = True
            (d / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
            self.assertEqual(check(d, 30, **storage), dict(result, **storage))
            with self.assertRaisesRegex(ValueError, "height journal"):
                check(d, 30, resident_index=True, packed_journal=True)
            for name, key in (("events.jsonl", "packed_journal"), ("events.jsonl", "height_journal"),
                              ("benchmark.json", "resident_index"),
                              ("report.json", "app_hash")):
                path = d / name
                saved = path.read_text()
                field = json.dumps(key) + ":"
                path.write_text(saved.replace(field, field + " false, " + field))
                with self.assertRaisesRegex(ValueError, "duplicate JSON"):
                    check(d, 30, **storage)
                path.write_text(saved)


class CompactInventory(unittest.TestCase):
    def test_height_journal_observations(self):
        report = dict(height=31, app_hash="f" * 64)
        bench = dict(resident_index=True)
        flat = dict(resident_index=True, packed_journal=True)
        profile = dict(height_journal=True, **flat)
        events = [dict(kind=kind, **profile) for kind in ("ready", "load")]
        events += [dict(kind=kind, node=i, result="durable=32 verified=31 root=" + report["app_hash"], **profile)
                   for kind in ("replica", "cold_replica") for i in range(5)]

        def verify():
            check_index_profile(events, bench, cold=True, report=report, **profile)

        verify()
        for item in (bench, report):
            for marker in (True, False):
                with patch.dict(item, height_journal=marker), self.assertRaisesRegex(ValueError, "plain journal"):
                    verify()
        for key in ("packed_journal", "resident_index", "trim_observer_wal"):
            with patch.dict(report, {key: False}), self.assertRaisesRegex(ValueError, "plain journal"):
                verify()
        for item in events:
            with patch.dict(item), self.assertRaisesRegex(ValueError, "height journal"):
                del item["height_journal"]
                verify()
            for value in (None, 1, False, "true"):
                with patch.dict(item, height_journal=value), self.assertRaisesRegex(ValueError, "height journal"):
                    verify()
        for key in flat:
            with patch.dict(profile, {key: False}), self.assertRaisesRegex(ValueError, "height journal options"):
                verify()
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            publications = [path / name for name in ("summary.json", "resources.json")]
            for file in publications:
                file.write_text(json.dumps(profile))
            check_index_publication(path, **profile)
            with self.assertRaisesRegex(ValueError, "height journal"):
                check_index_publication(path, **flat)
            for file in publications:
                for bad in (flat, dict(flat, height_journal=1), dict(flat, height_journal=False)):
                    file.write_text(json.dumps(bad))
                    with self.assertRaisesRegex(ValueError, "height journal"):
                        check_index_publication(path, **profile)
                file.write_text('{"height_journal":false,' + json.dumps(profile)[1:])
                with self.assertRaisesRegex(ValueError, "duplicate JSON"):
                    check_index_publication(path, **profile)
                file.write_text(json.dumps(profile))

    def test_packed_journal_observations(self):
        report = dict(height=31, app_hash="f" * 64)
        profile = dict(packed_journal=True)
        events = [dict(kind="ready", **profile), dict(kind="load", **profile)]
        events += [dict(kind=kind, node=i, result="durable=32 verified=31 root=" + report["app_hash"], **profile)
                   for kind in ("replica", "cold_replica") for i in range(5)]
        check_index_profile(events, {}, False, True, report, **profile)
        for item in events:
            for value in (None, 1, False, "packed"):
                with patch.dict(item, packed_journal=value), self.assertRaisesRegex(ValueError, "journal"):
                    check_index_profile(events, {}, False, True, report, **profile)
        with self.assertRaisesRegex(ValueError, "journal"):
            check_index_profile(events, {}, False, True, report)
        with self.assertRaisesRegex(ValueError, "journal"):
            check_index_profile(events, profile, False, True, report, **profile)
        with self.assertRaisesRegex(ValueError, "incomplete"):
            check_index_profile(events[:-1], {}, False, True, report, **profile)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            for name in ("summary.json", "resources.json"):
                with self.assertRaises(ValueError):
                    check_index_publication(path, False, **profile)
                (path / name).write_text(json.dumps(profile))
            check_index_publication(path, False, **profile)
            with self.assertRaises(ValueError):
                check_index_publication(path, False)

    def test_resident_index_observations(self):
        root = "f" * 64
        report = dict(height=31, app_hash=root)
        bench = dict(resident_index=True)
        events = [dict(kind="ready", **bench), dict(kind="load", **bench)]
        events += [dict(kind=kind, node=i, result=f"durable=32 verified=31 root={root}", **bench)
                   for kind in ("replica", "cold_replica") for i in range(5)]
        check_index_profile(events, bench, True, True, report)
        for item in [bench, *events]:
            for value in (None, 1, False, "resident"):
                with patch.dict(item, resident_index=value), self.assertRaisesRegex(ValueError, "index"):
                    check_index_profile(events, bench, True, True, report)
        with self.assertRaisesRegex(ValueError, "index"):
            check_index_profile(events, {}, False, True)
        for partial in (events[:-1], events[1:], events[:2] + events[3:]):
            with self.assertRaisesRegex(ValueError, "incomplete"):
                check_index_profile(partial, bench, True, True, report)
        for edit in (dict(node=3), dict(result=""), dict(result=f"durable=30 verified=31 root={root}")):
            with patch.dict(events[-1], edit), self.assertRaises(ValueError):
                check_index_profile(events, bench, True, True, report)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            check_index_publication(path, False)
            for name in ("summary.json", "resources.json"):
                with self.assertRaises(ValueError):
                    check_index_publication(path, True)
                (path / name).write_text(json.dumps(bench))
            check_index_publication(path, True)
            with self.assertRaises(ValueError):
                check_index_publication(path, False)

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

            def store(node, tip, size, first=33):
                base = first if node < 4 else 1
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

            def verify(timeout=600, two_hours=False):
                (path / "cold.json").write_text(json.dumps(cold))
                (path / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
                return check_cold(path, report, timeout, two_hours=two_hours)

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

            cold["elapsed_ns"] = 900_000_000_000
            events[1:1] = [dict(kind="cold_start", target=105, elapsed=10),
                           dict(kind="cold_stopped", heights=[105]*5, elapsed_ns=cold["elapsed_ns"], elapsed=915)]
            self.assertEqual(verify(1800)["elapsed_ns"], cold["elapsed_ns"])
            with self.assertRaisesRegex(ValueError, "cold progress"):
                verify()
            events[2]["elapsed"] = 900
            with self.assertRaisesRegex(ValueError, "cold observations"):
                verify(1800)

            cold["elapsed_ns"] = 7200 * 10**9
            events[2].update(elapsed=7210, elapsed_ns=cold["elapsed_ns"])
            self.assertEqual(verify(7200)["elapsed_ns"], cold["elapsed_ns"])
            with self.assertRaisesRegex(ValueError, "cold progress"):
                verify(1800)
            with patch.dict(events[2], elapsed=7209.999), self.assertRaisesRegex(ValueError, "cold observations"):
                verify(7200)
            cold["elapsed_ns"] += 1
            with self.assertRaisesRegex(ValueError, "cold progress"):
                verify(7200)

            # All four compact stores have advanced beyond the complete
            # old archive. The observer still covers every previous hash.
            fresh[:] = [store(i, 181 + i % 2, 4096, first=113) for i in range(5)]
            cold["elapsed_ns"] = 900_000_000_000
            events[2].update(elapsed=915, elapsed_ns=cold["elapsed_ns"], heights=[181] * 5)
            cold["heights"] = events[2]["heights"]
            for event, item in zip(events[3:], fresh):
                event["result"] = f"durable={item['tip']} verified=99 root={root}"
            with self.assertRaisesRegex((ValueError, RuntimeError), "wrong retained heights"):
                verify(1800)
            self.assertEqual(verify(7200, True)["stores"][0]["base"], 113)
            for node, index in [(4, 100), (4, 120), (1, 0), (2, -1), (3, -1)]:
                hashes = fresh[node]["hashes"]
                old = hashes[index]
                hashes[index] = "b" * 64
                with self.subTest(node=node, index=index), self.assertRaisesRegex(
                        (RuntimeError, ValueError), "hash mismatch|hash disagreement"):
                    verify(7200, True)
                hashes[index] = old
            # An observer unable to bridge the gap cannot link the histories.
            fresh[4] = store(4, 110, 4096)
            with self.assertRaisesRegex((RuntimeError, ValueError), "wrong retained heights"):
                verify(7200, True)

    def test_observer_archive_and_natural_rotation(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)
            report = dict(height=99, app_hash="a"*64, confirmed=3)
            # The same bytes and positions as TestObserverSearchDigestAcrossEmptyBlocks.
            proof = dict(count=3, sha256="a47622c7d1208570c20f6dc245abad829200f3a9a8cce0adabce302581fca16a")
            transfers = {1: ["YWxwaGE=", "YmV0YQ=="], 3: ["Z2FtbWE="]}
            blocks = [dict(Commit=dict(height=str(h), block_id=dict(hash=f"{h:064x}")),
                           Block=dict(data=dict(txs=transfers.get(h))))
                      for h in range(1, 101)]
            (path / "node4.json").write_text(json.dumps(blocks[-1]))
            rotation = 10 << 20
            events = [dict(kind="ready", cold_restart=True, compact_validators=True), dict(kind="load")]

            def inventory(tip, kind):
                stores = []
                for i in range(5):
                    events.append(dict(kind=kind, node=i, result=f"durable={tip} verified=99 root={report['app_hash']}"))
                    base = 1 if i == 4 else 33
                    sizes = dict.fromkeys(("state.db", "qnr2.db", "blockstore.db"), 4096)
                    sizes["cs.wal"] = rotation * (2 if kind == "replica" else 1) + 4096
                    item = dict(bytes=sizes, base=base, tip=tip, hashes=[f"{h:064x}" for h in range(base, tip + 1)])
                    if i == 4:
                        sizes["tx_index.db"] = 4096
                        item["tx_search"] = proof.copy()
                    stores.append(item)
                return stores

            previous = inventory(102, "replica")
            current = inventory(105, "cold_replica")
            for event in events:
                event["trim_observer_wal"] = True
            tails = [dict(node=i, before={"wal.012": rotation, "wal.013": rotation}, after={"wal.013": rotation},
                          before_sha256={"wal.012": "a"*64, "wal.013": "b"*64}, after_sha256={"wal.013": "b"*64})
                     for i in range(5)]
            tails[4]["startup"] = dict(height=102, segments=1)
            cold = dict(stores=current, elapsed_ns=10**9, heights=[105]*5, tails=tails)

            def verify():
                (path / "compact.json").write_text(json.dumps(previous))
                (path / "cold.json").write_text(json.dumps(cold))
                (path / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
                (path / "blocks.jsonl").write_text("".join(json.dumps(b)+"\n" for b in blocks[:-1]))
                check_index_profile(events, {}, False, True, report, trim_observer_wal=True)
                report["stores"] = check_inventory(path, report, trim_observer_wal=True)
                return check_cold(path, report, trim_observer_wal=True)

            measured = verify()
            summary = measured["stores"][4]
            self.assertEqual(summary["first_block_hash"], f"{1:064x}")
            self.assertEqual(summary["tx_search"], proof)
            self.assertEqual(summary["sealed_bytes_removed"], rotation)
            self.assertEqual(summary["wal_bytes_saved"], rotation)
            self.assertEqual(summary["startup_segments_removed"], 1)
            # A group near the engine cap can lose a segment independently.
            # Its smaller size alone cannot establish startup maintenance.
            with patch.dict(previous[4]["bytes"], {"cs.wal": (1 << 30) + rotation}), \
                    patch.dict(current[4]["bytes"], {"cs.wal": 1 << 30}), \
                    patch.dict(tails[4], {"startup": None}), self.assertRaisesRegex(ValueError, "startup receipt"):
                verify()
            verify()
            for i, item in enumerate(measured["stores"]):
                expected = json.dumps(tails[i], sort_keys=True, separators=(",", ":")).encode("ascii")
                self.assertEqual(item["wal_inventory_sha256"], sha256(expected).hexdigest())
            for name, key in (("events.jsonl", "trim_observer_wal"), ("blocks.jsonl", "txs"),
                              ("node4.json", "height"), ("compact.json", "tx_search"),
                              ("cold.json", "wal.012")):
                target = path / name
                original = target.read_text()
                field = json.dumps(key) + ":"
                target.write_text(original.replace(field, field + " null, " + field, 1))
                with self.subTest(name=name), self.assertRaisesRegex(ValueError, "duplicate JSON"):
                    if name == "cold.json":
                        check_cold(path, report, trim_observer_wal=True)
                    else:
                        check_inventory(path, report, trim_observer_wal=True)
                target.write_text(original)
            profile = dict(resident_index=True, packed_journal=True, trim_observer_wal=True)
            for event in events:
                event.update(profile)
            check_index_profile(events, {"resident_index": True}, cold=True, report=report, **profile)
            with self.assertRaisesRegex(ValueError, "observer WAL option"):
                check_index_profile(events, {"resident_index": True, "trim_observer_wal": False},
                                    cold=True, report=report, **profile)
            for event in events:
                del event["packed_journal"], event["resident_index"]
            (path / "summary.json").write_text(json.dumps(dict(cold=measured, **profile)))
            (path / "resources.json").write_text(json.dumps(profile))
            with self.assertRaisesRegex(ValueError, "wrong publication duration"):
                check_index_publication(path, **profile, result=dict(cold=measured, diagnostics={}, **profile))
            for i in (0, 4):
                with patch.dict(tails[i]["before_sha256"], {"wal.012": "c"*64}), \
                        self.assertRaisesRegex(ValueError, "changed run summary"):
                    check_index_publication(path, **profile, result=dict(cold=verify(), **profile))
            with self.assertRaisesRegex(ValueError, "observer WAL profile"):
                check_index_profile(events, {}, False, True)
            with self.assertRaisesRegex(ValueError, "cold recovery"):
                check(path, 300, compact=True, trim_observer_wal=True)
            for obj, key, value, error in (
                    (events[0], "trim_observer_wal", 1, "WAL profile"),
                    (events[-1], "trim_observer_wal", False, "WAL profile"),
                    (cold, "tails", tails[:4], "incomplete cold"),
                    (cold, "tails", list(reversed(tails)), "wrong WAL inventory node"),
                    (tails[0], "node", False, "wrong WAL inventory node"),
                    (tails[0]["before"], "wal.012", rotation-1, "natural WAL"),
                    (tails[4]["before"], "wal.012", rotation-1, "natural WAL"),
                    (tails[4], "startup", None, "startup receipt"),
                    (tails[4]["startup"], "height", 101, "startup receipt"),
                    (tails[4]["startup"], "segments", 2, "startup receipt"),
                    (tails[4]["startup"], "segments", True, "startup receipt"),
                    (tails[1], "startup", tails[4]["startup"], "unexpected observer"),
                    (tails[4]["after_sha256"], "wal.013", "c"*64, "modified WAL"),
                    (current[4]["bytes"], "cs.wal", 3 * rotation, "WAL reduction"),
                    (current[4]["bytes"], "tx_index.db", 0, "incomplete observer"),
                    (current[4], "hashes", ["0"*64] + current[4]["hashes"][1:], "block hash mismatch"),
                    (previous[4]["tx_search"], "count", 3.0, "observer search"),
                    (current[4]["tx_search"], "sha256", "d"*64, "observer search"),
                    (current[4], "tx_search", None, "observer search"),
                    (previous[2], "tx_search", proof, "unexpected observer search"),
                    (blocks[0]["Block"]["data"], "txs", ["YmV0YQ==", "YWxwaGE="], "observer search")):
                with self.subTest(key=key), patch.dict(obj, {key: value}), \
                        self.assertRaisesRegex((ValueError, RuntimeError), error):
                    verify()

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

            def verify(long_run=False):
                (path / "compact.json").write_text(json.dumps(stores))
                (path / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
                return check_inventory(path, report, long_run=long_run)

            self.assertEqual([s["count"] for s in verify()], [70]*4 + [102])
            with self.assertRaisesRegex(ValueError, "final height"):
                verify(True)
            events.insert(1, dict(kind="finished", heights=[100, 101, 102, 100, 102]))
            self.assertEqual(verify(True), verify())
            for heights in ([99, 100, 100, 100, 100], [102, 102, 102, 102, 103]):
                with patch.dict(events[1], heights=heights), self.assertRaisesRegex(ValueError, "final height"):
                    verify(True)
            events.pop(1)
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
