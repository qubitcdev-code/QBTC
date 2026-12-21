"""Exercise the two-hour acceptance boundaries without live nodes."""

from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import check_qnr2_sustained as check
from qnr2_concurrent import summarize


class Timing(unittest.TestCase):
    def test_last_rolling_minute_and_full_duration(self):
        # Share one clock record per second. Timing and admission are
        # checked independently on real receipts by the existing fixtures.
        rows = []
        for second in range(7200):
            t = second * 1_000_000
            rows.extend([dict(SentUS=t, AckUS=t, IncludedUS=t+100,
                              ConfirmedUS=t+500_000, Status="admitted")] * 110)
        end = 7_200_000_000
        with patch.object(check, "timings", side_effect=lambda *_: {}):
            result = check.performance(rows, 7200, end)
            self.assertEqual(len(result["windows"]), 120)
            self.assertEqual(result["slowest_minute"]["confirmed"], 6600)
            self.assertEqual(result["windows"][-1]["end"], 7200)
            # Five delayed batches before the boundary and one after it.
            # Both fixed minutes pass. A rolling minute loses 660, even
            # when the first 30-minute profile would already have ended.
            for boundary in (1800, 7140):
                for second in range(boundary-5, boundary+1):
                    rows[second * 110]["ConfirmedUS"] = boundary * 1_000_000 + 1_500_000
                minimum = check.slowest_minute(rows, 7200)
                self.assertEqual(minimum["confirmed"], 5940)
                self.assertLess(minimum["start_us"], boundary * 1_000_000)
                self.assertGreater(minimum["end_us"], boundary * 1_000_000)
                with self.assertRaisesRegex(ValueError, "rolling minute"):
                    check.performance(rows, 7200, end)
                for second in range(boundary-5, boundary+1):
                    rows[second * 110]["ConfirmedUS"] = second * 1_000_000 + 500_000
        for elapsed in (end - 1, end + 180_000_001):
            with self.assertRaisesRegex(ValueError, "wrong duration"):
                check.timings(rows, 110, 7200, elapsed)
        with self.assertRaisesRegex(ValueError, "below target with drain"):
            check.windows(rows, 7200, 7_920_000_001)
        for key, bad in (("Status", "unknown"), ("SentUS", end)):
            with patch.dict(rows[-1], {key: bad}), self.assertRaisesRegex(ValueError, "late offer"):
                check.windows(rows, 7200, end)
        rows.pop()
        with self.assertRaisesRegex(ValueError, "incomplete workload"):
            check.windows(rows, 7200, end)

    def test_late_ack_and_peak_rpc(self):
        rows = [dict(SentUS=t, AckUS=100, ConfirmedUS=50) for t in range(33)]
        with patch.object(check, "timings", side_effect=lambda *_: {}), \
                patch.object(check, "windows", return_value=[]), \
                patch.object(check, "slowest_minute", return_value={"confirmed": 6000}):
            with self.assertRaisesRegex(ValueError, "worker limit"):
                check.performance(rows, 7200, 7_200_000_000)
            rows[0]["AckUS"] = 32
            self.assertEqual(check.performance(rows, 7200, 7_200_000_000)["peak_rpc_overlap"], 32)

    def test_latency_and_exact_charges(self):
        rows = [dict(SentUS=t-5, AckUS=t-4, IncludedUS=t-3, ConfirmedUS=t)
                for t in range(10, 7_200_000_000, 300_000_000)]
        details = check.diagnostics(rows + [dict(rows[-1], ConfirmedUS=7_200_000_000)], 7200)
        self.assertEqual(len(details["latency"]), 24)
        self.assertEqual(details["latency"][-1]["end"], 7200)
        self.assertEqual(details["windows"][-1]["aligned"], 120)
        self.assertEqual(details["confirmed_in_drain"], 1)
        for seconds, total in ((1800, 3_696_000), (7200, 14_784_000)):
            result = dict(fees=total, credits=total // 2, burned=total // 2)
            check.check_charges(seconds, result)
            for key in result:
                with patch.dict(result, {key: result[key] - 1}), self.assertRaisesRegex(ValueError, "charges"):
                    check.check_charges(seconds, result)


NAMES = [f"run-{i}" for i in range(5)]


def pinned_manifest():
    # Keep the public test vector's four voting keys and payout owners.
    path = Path(__file__).resolve().parents[2] / "docs/protocol/testdata/native-v1/vectors.json"
    raw = bytes.fromhex(json.loads(path.read_text())["manifest"])
    slots = [raw[44 + i * 1992:44 + (i+1) * 1992] for i in range(4)]
    validators = [slot[:-40].hex() for slot in slots]
    grant = (bytes(1) + (100 * 10**18 // 1024).to_bytes(16, "little") + slots[0][-32:] +
             (1).to_bytes(8, "little"))
    manifest = b"QNR2" + raw[4:44] + b"".join(slots) + (1024).to_bytes(4, "little") + grant * 1024
    return manifest, validators


def stats(t, phase="running"):
    return dict(kind="stats", elapsed=t, phase=phase, free_bytes=6 << 30, available_bytes=1 << 30,
                usage=[name + " 2% 3MiB / 4GiB" for name in NAMES], rss_kib=[2000]*5,
                data_bytes=[4096]*5, log_bytes=[200]*5, heights=[int(t)+2]*5,
                io=dict(device="vda", read_sectors=t, written_sectors=t*5,
                        some_us=t*8000, full_us=t*1000))


class Timeline(unittest.TestCase):
    def test_sampling_io_and_reserves(self):
        manifest, validators = pinned_manifest()
        pin = sha256(manifest).hexdigest()
        ready = dict(kind="ready", time=0, elapsed=0, duration=7200, rate=110, policy="fifo", manifest_sha256=pin,
                     heights=[3]*5, node_sha256="1"*64, load_sha256="2"*64,
                     nodes=NAMES, validators=validators[::-1], free_bytes=80 << 30, available_bytes=4 << 30)
        load = dict(kind="load", time=2, elapsed=2, seconds=7200, rate=110, policy="fifo")
        active = [stats(t) for t in range(3, 7203, 10)]
        finished = dict(kind="finished", elapsed=7205, observed_seconds=7203, heights=[7207]*5)
        events = [ready, stats(1, "before"), load, *active, stats(7204, "after"), finished,
                  dict(kind="shutdown", elapsed=7206, nodes=NAMES)]
        events.extend(dict(kind="replica", elapsed=7207+i) for i in range(5))
        events.extend([dict(kind="cold_start", elapsed=7300, nodes=NAMES),
                       dict(kind="cold_stopped", elapsed=7450, nodes=NAMES)])
        events.extend(dict(kind="cold_replica", elapsed=7451+i) for i in range(5))
        events.append(dict(kind="limits", elapsed=7456, min_free_bytes=6 << 30, min_available_bytes=1 << 30))

        def verify():
            return check.check_observations(events, 7_201_000_000, pin, 1.9, 7200, validators=set(validators))

        observed = verify()
        del ready["validators"]
        with self.assertRaisesRegex(ValueError, "validator set"):
            verify()
        ready["validators"] = validators
        self.assertEqual(verify(), observed)
        for bad in (validators[:3], validators + validators[:1], validators[:3] + validators[:1],
                    validators[:3] + ["00" * 1952], validators[:3] + [None], validators[:3] + [validators[3].upper()]):
            with patch.dict(ready, validators=bad), self.assertRaisesRegex(ValueError, "validator set"):
                verify()
        self.assertEqual(observed["samples"], 720)
        io = observed["guest_io"]
        self.assertEqual(len(io["windows"]), 24)
        self.assertEqual(io["total"]["read_bytes"], 7190 * 512)
        self.assertEqual(io["total"]["written_bytes"], 7190 * 512 * 5)
        self.assertEqual(io["total"]["full_pct"], 0.1)
        for row, key, bad, error in (
                (load, "seconds", 1800, "profile"),
                (ready, "duration", 7200.0, "profile"),
                (ready, "free_bytes", (80 << 30)-1, "reserve"),
                (ready, "available_bytes", (4 << 30)-1, "reserve"),
                (events[-1], "min_free_bytes", 3 << 30, "reserve"),
                (events[-1], "min_available_bytes", (1 << 30)-1, "reserve"),
                (active[-1]["io"], "device", "vdb", "guest I/O"),
                (active[-1]["io"], "written_sectors", 0, "guest I/O"),
                (active[-1]["io"], "some_us", -1, "guest I/O"),
                (active[-1]["io"], "full_us", 10**10, "guest I/O"),
                (active[-1], "elapsed", 7202, "resource samples")):
            with self.subTest(key=key), patch.dict(row, {key: bad}), self.assertRaisesRegex(ValueError, error):
                verify()


class Evidence(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name)

    def test_receipt_boundaries(self):
        path = self.path / "transactions.jsonl"
        row = dict(Index=0, Hash="1"*64, Fee=8, SentUS=1, AckUS=10, Status="admitted",
                   Height=2, IncludedUS=5, ConfirmedUS=8)
        line = json.dumps(row)
        path.write_text(line.ljust(1023) + "\n")
        self.assertEqual(list(check.two_hour_receipts(path)), [row])
        for bad in (line.ljust(1024) + "\n", line, line[:-1] + ', "Index":0}\n',
                    json.dumps(dict(row, extra=True)) + "\n", json.dumps(dict(row, Status="unknown")) + "\n"):
            path.write_text(bad)
            with self.assertRaises(ValueError):
                list(check.two_hour_receipts(path))

    def test_pin_profile_and_signed_successors(self):
        path = self.path
        manifest, validators = pinned_manifest()
        pin = sha256(manifest).hexdigest()
        (path / "manifest.bin").write_bytes(manifest)
        for name in ("started", "compact.json", "cold.json", "blocks.jsonl", "transactions.jsonl"):
            (path / name).write_text("{}\n")
        (path / "collected").touch()
        (path / "events.jsonl").write_text('{"kind":"ready","compact_validators":true,"cold_restart":true}\n')
        (path / "benchmark.json").write_text('{"rate":110,"seconds":1800}')
        report = dict(height=10, chain="demo", app_hash="a"*64, results_hash="b"*64, successor="c"*64)
        (path / "report.json").write_text(json.dumps(report))
        header = dict(height="11", chain_id="demo", app_hash="A"*64, last_results_hash="B"*64)
        signed = dict(Block=dict(header=header, data=dict(txs=None)),
                      Commit=dict(height="11", block_id=dict(hash="C"*64)))
        for i in range(5):
            (path / f"node{i}.json").write_text(json.dumps(signed))
        self.assertEqual(check.two_hour_files(path, pin), set(validators))
        for other in (None, "0"*64, pin.upper()):
            with self.assertRaisesRegex(ValueError, "pin"):
                check.two_hour_files(path, other)
        with self.assertRaisesRegex(ValueError, "wrong sustained profile"):
            check.check(path, 7200, compact=True, cold=True, manifest_pin=pin)
        for key, bad in (("height", "10"), ("chain_id", "other"), ("app_hash", "0"*64),
                         ("last_results_hash", "a"*64)):
            with patch.dict(header, {key: bad}), self.assertRaisesRegex(ValueError, "wrong signed successor"):
                (path / "node3.json").write_text(json.dumps(signed))
                check.two_hour_files(path, pin)
        (path / "node3.json").write_text("")
        with self.assertRaisesRegex(ValueError, "missing signed successor"):
            check.two_hour_files(path, pin)
        (path / "blocks.jsonl").write_text("")
        with self.assertRaisesRegex(ValueError, "blocks.jsonl"):
            check.two_hour_files(path, pin)

    def test_publication_requires_matching_summaries(self):
        samples = [stats(1, "before"), stats(7203, "after")]
        path, pin = self.path, "d"*64
        (path / "events.jsonl").write_text("".join(json.dumps(e) + "\n" for e in samples))
        limits = dict(min_free_bytes=6 << 30, min_available_bytes=1 << 30)
        result = dict(height=20200, app_hash="a"*64, observations=limits)
        resources = dict(rate=110, seconds=7200, policy="fifo", manifest_sha256=pin,
                         height=20200, app_hash="a"*64, resources=summarize(samples), **limits)
        (path / "summary.json").write_text(json.dumps(result))
        with self.assertRaisesRegex(ValueError, "resources.json"):
            check.check_publication(path, pin, result)
        (path / "resources.json").write_text(json.dumps(resources))
        check.check_publication(path, pin, dict(result, diagnostics={}))
        with self.assertRaisesRegex(ValueError, "resource report"):
            check.check_publication(path, "f"*64, result)
        with self.assertRaisesRegex(ValueError, "run summary"):
            check.check_publication(path, pin, dict(result, height=20199))
        (path / "summary.json").write_text(json.dumps(dict(result, resident_index=True)))
        with self.assertRaisesRegex(ValueError, "resource report"):
            check.check_publication(path, pin, dict(result, resident_index=True))
        (path / "resources.json").write_text(json.dumps(dict(resources, resident_index=True)))
        check.check_publication(path, pin, dict(result, resident_index=True))
        profile = dict(resident_index=True, packed_journal=True, trim_observer_wal=True)
        (path / "summary.json").write_text(json.dumps(dict(result, **profile)))
        with self.assertRaisesRegex(ValueError, "resource report"):
            check.check_publication(path, pin, dict(result, **profile))
        (path / "resources.json").write_text(json.dumps(dict(resources, **profile)))
        check.check_publication(path, pin, dict(result, **profile))
        (path / "run-status.json").write_text('{"outcome":"incomplete"}')
        with patch("sys.argv", ["check", "--seconds", "7200", "--manifest-pin", pin, str(path)]), \
                self.assertRaisesRegex(ValueError, "incomplete benchmark"):
            check.main()


if __name__ == "__main__":
    unittest.main()
