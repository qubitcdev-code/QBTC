"""Verify interruption reporting independently from acceptance."""

import json
from hashlib import sha256
from itertools import combinations_with_replacement
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import inspect_qnr2_interruption as report


class Minutes(unittest.TestCase):
    def test_minimum_matches_exhaustive_microsecond_scan(self):
        width = 60_000_000
        last = 7
        choices = [1, 3, last - 1, last, width - 1, width, width + 3, width + last]
        for times in combinations_with_replacement(choices, 4):
            expected = min((sum(start <= t < start + width for t in times), start)
                           for start in range(last + 1))
            result = report.slowest(times, width + last)
            self.assertEqual((result["confirmed"], result["start_us"]), expected)

    def test_edges_and_groups(self):
        end = 60_000_000
        self.assertIsNone(report.slowest([], end - 1))
        self.assertEqual(report.slowest([], end)["confirmed"], 0)
        # The last microsecond matters. Endpoints on the right do not count.
        times = [345, 345, end + 346, end + 349]
        self.assertEqual(report.slowest(times, end + 345)["confirmed"], 2)
        self.assertEqual(report.slowest(times, end + 346),
                         dict(start_us=346, end_us=end + 346, confirmed=0,
                              confirmed_tps=0, below_target=True))
        self.assertFalse(report.slowest([1] * 6000 + [end], end)["below_target"])

    def test_crossing_fixed_minutes_and_excluding_drain(self):
        times = [10_000_000] * 6000 + [115_000_000] * 6000
        result = report.slowest(times, 120_000_000)
        self.assertEqual((result["start_us"], result["confirmed"]), (10_000_001, 0))
        # One observation per complete minute, then no confirmations in drain.
        times = [i * 60_000_000 + 1 for i in range(30)]
        self.assertEqual(report.slowest(times, 1_950_000_000)["confirmed"], 1)
        self.assertEqual(report.slowest(times, 1_950_000_000, 7200)["confirmed"], 0)


def slot(i, status="unsent", **fields):
    row = dict(Index=i, Hash=f"{i:064x}", Fee=8 << (i % 3), Status=status,
               SentUS=0, AckUS=0, Height=0, IncludedUS=0, ConfirmedUS=0)
    row.update(fields)
    return row


class Interrupted(unittest.TestCase):
    def setUp(self):
        # Keep the same clock units with a two-lane, four-slot fixture.
        profile = patch.multiple(report, LANES=2, RATE=2, LONG_SECONDS=2)
        profile.start()
        self.addCleanup(profile.stop)
        self.elapsed = 1_200_000
        self.rows = [
            slot(0, "admitted", SentUS=100, AckUS=550_000, Height=2, IncludedUS=700_000),
            slot(1, "unknown", SentUS=500_001, AckUS=1_100_000, Height=2, IncludedUS=700_001),
            slot(2, Hash="", Fee=0),
            slot(3, Hash="", Fee=0),
        ]

    def inspect(self):
        return report.summarize(iter(self.rows), self.elapsed)

    def test_unconfirmed_parent(self):
        result = self.inspect()
        self.assertEqual((result["sent"], result["unsent"], result["included"], result["confirmed"]),
                         (2, 2, 2, 0))
        self.assertEqual(result["included_without_confirmation"], 2)
        self.assertIsNone(result["partial_confirmation_height"])
        self.assertIsNone(result["slowest_complete_minute"])
        first = result["first_unsent"]
        self.assertEqual((first["index"], first["lane"], first["due_us"]), (2, 0, 1_000_000))
        self.assertEqual(first["parent"], dict(index=0, status="admitted", sent_us=100,
                                               send_delay_us=100, time_to_reuse_at_send_us=999_900,
                                               height=2, included_us=700_000, confirmed_us=None,
                                               confirmed_by_due=False))

    def test_signing_failure_inside_final_batch(self):
        self.rows[0]["ConfirmedUS"] = 900_000
        result = self.inspect()
        self.assertEqual(result["partial_confirmation_height"], 2)
        self.assertEqual((result["confirmed"], result["included_without_confirmation"]), (1, 1))
        self.assertEqual(result["by_ack"]["unknown"]["confirmed"], 0)
        # Equal inclusion times do not establish an order within a block.
        self.rows[0]["IncludedUS"] = 700_001
        self.assertEqual(self.inspect()["partial_confirmation_height"], 2)
        self.assertIsNone(report.check_blocks({2: [(1, 4)] * 128}))
        for blocks in ({2: [(1, 4)] * 129},
                       {2: [(1, 4), (2, 0)], 3: [(5, 0)]},
                       {2: [(1, 0)], 3: [(5, 0)]},
                       {2: [(1, 4), (5, 0)]},
                       {2: [(1, 4), (2, 5)]},
                       {2: [(1, 4)], 3: [(3, 5)]}):
            with self.subTest(blocks=blocks), self.assertRaises(ValueError):
                report.check_blocks(blocks)

    def test_observation_ends_before_reuse(self):
        self.elapsed = 999_999
        self.rows[1]["AckUS"] = 800_000
        with self.assertRaisesRegex(ValueError, "first unsent slot"):
            self.inspect()
        self.elapsed += 1
        first = self.inspect()["first_unsent"]
        self.assertIs(first["parent"]["confirmed_by_due"], False)
        self.rows[:2] = [slot(0), slot(1)]
        self.assertIsNone(self.inspect()["first_unsent"]["parent"])

    def test_only_last_confirmed_parent_can_lack_its_child(self):
        for row in self.rows[:2]:
            row["ConfirmedUS"] = 900_000
        with self.assertRaisesRegex(ValueError, "multiple missing"):
            self.inspect()
        self.rows[3] = slot(3)
        with self.assertRaisesRegex(ValueError, "missing earlier"):
            self.inspect()
        self.rows[2:] = [slot(2), slot(3, Hash="", Fee=0)]
        self.assertEqual(self.inspect()["confirmed"], 2)

    def test_no_partial_batch_after_last_lane_reuse(self):
        self.elapsed = 2_100_000
        for row in self.rows[:2]:
            row["ConfirmedUS"] = 900_000
        self.rows[2:] = [
            slot(2, "admitted", SentUS=1_010_000, AckUS=1_020_000, Height=4,
                 IncludedUS=1_800_000, ConfirmedUS=1_950_000),
            slot(3, "admitted", SentUS=1_510_000, AckUS=1_520_000, Height=4,
                 IncludedUS=1_800_001)]
        with self.assertRaisesRegex(ValueError, "partial batch without"):
            self.inspect()
        self.rows[3]["ConfirmedUS"] = 1_950_000
        # Even a full set of timestamps cannot override a failed recovery.
        result = self.inspect()
        self.assertEqual(result["confirmed"], 4)
        self.assertFalse(result["accepted"])

    def test_rpc_worker_limit(self):
        with patch.multiple(report, LANES=33, RATE=33, LONG_SECONDS=1):
            rows = [slot(i, "unknown", SentUS=995_000, AckUS=1_000_000) for i in range(33)]
            with self.assertRaisesRegex(ValueError, "worker limit"):
                report.summarize(rows, self.elapsed)
            rows[0].update(SentUS=900_000, AckUS=995_000)
            self.assertEqual(report.summarize(rows, self.elapsed)["peak_rpc_overlap"], 32)

    def test_unknown_confirmed_before_ack(self):
        self.elapsed = 1_500_000
        for row in self.rows[:2]:
            row["ConfirmedUS"] = 900_000
        self.rows[2:] = [slot(2, "admitted", SentUS=1_000_000, AckUS=1_100_000), slot(3)]
        result = self.inspect()
        self.assertEqual(result["by_ack"]["unknown"], dict(sent=1, included=1, confirmed=1))
        self.assertEqual(result["no_observed_inclusion"], 1)
        self.assertEqual(result["first_unsent"]["parent"]["index"], 1)
        self.assertTrue(result["first_unsent"]["parent"]["confirmed_by_due"])

    def test_complete_prefix_is_still_incomplete(self):
        self.elapsed = 2_100_000
        for row in self.rows[:2]:
            row["ConfirmedUS"] = 900_000
        self.rows[2:] = [slot(2, "rejected", SentUS=1_000_000, AckUS=1_000_001),
                         slot(3, "mismatch", SentUS=1_500_000, AckUS=1_500_001)]
        result = self.inspect()
        self.assertIsNone(result["first_unsent"])
        self.assertFalse(result["accepted"])
        self.assertEqual(result["by_ack"]["rejected"]["sent"], 1)
        self.assertEqual(result["by_ack"]["mismatch"]["sent"], 1)

    def test_invalid_receipts(self):
        for i, change in [
                (0, dict(Index=False)), (0, dict(Index=1)), (0, dict(Extra=1)), (0, dict(AckUS=99)),
                (0, dict(SentUS=1.5)), (1, dict(SentUS=499_999)), (1, dict(ConfirmedUS=600_000)),
                (1, dict(AckUS=self.elapsed + 1)), (0, dict(IncludedUS=0)), (1, dict(Height=0)),
                (0, dict(Height=3)), (1, dict(ConfirmedUS=900_000)), (0, dict(Status="pending")),
                (1, dict(Hash=self.rows[0]["Hash"])), (1, dict(Hash="F" * 64)), (0, dict(Fee=16)),
                (1, dict(Hash="", Fee=0)), (2, dict(SentUS=1)), (2, dict(Fee=1)),
                (2, dict(Hash="a" * 64, Fee=32)), (3, dict(Height=-1))]:
            with self.subTest(change=change), self.assertRaises(ValueError):
                rows = list(self.rows)
                rows[i] = dict(rows[i], **change)
                report.summarize(rows, self.elapsed)
        for rows in (self.rows[:3], self.rows + [slot(4)], [slot(0)] + self.rows[1:]):
            with self.assertRaises(ValueError):
                report.summarize(rows, self.elapsed)

    def test_reuse_requires_successor_before_send(self):
        for row in self.rows[:2]:
            row["ConfirmedUS"] = 1_050_000
        self.rows[2] = slot(2, "admitted", SentUS=1_010_000, AckUS=1_100_000)
        with self.assertRaisesRegex(ValueError, "early lane reuse"):
            self.inspect()
        self.rows[2].update(SentUS=1_080_000, Height=3, IncludedUS=1_120_000)
        with self.assertRaisesRegex(ValueError, "early lane reuse"):
            self.inspect()

    def test_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            manifest = b"QNR2" + bytes(40 + 4 * 1992) + (2).to_bytes(4, "little") + bytes(114)
            pin = sha256(manifest).hexdigest()
            ready = dict(kind="ready", policy="fifo", duration=2, rate=2, manifest_sha256=pin,
                         cold_restart=True, compact_validators=True)
            bench = dict(seconds=2, rate=2, elapsed_us=self.elapsed)
            filenames = {"run-status.json": '{"outcome":"incomplete"}',
                         "events.jsonl": json.dumps(ready), "benchmark.json": json.dumps(bench),
                         "transactions.jsonl": "".join(json.dumps(row) + "\n" for row in self.rows)}
            (directory / "manifest.bin").write_bytes(manifest)
            for name, data in filenames.items():
                (directory / name).write_text(data)
            result = report.inspect(directory, pin)
            self.assertEqual(result["outcome"], "incomplete")
            self.assertFalse(result["accepted"] or result["signed_replay"])
            self.assertEqual(result["manifest_sha256"], pin)
            self.assertEqual({f.name for f in directory.iterdir()}, {*filenames, "manifest.bin"})
            for name, data in filenames.items():
                self.assertEqual((directory / name).read_text(), data)
            with self.assertRaisesRegex(ValueError, "wrong long profile"):
                report.inspect(directory, pin, 7200)
            with patch.object(report, "TWO_HOURS", 3):
                (directory / "events.jsonl").write_text(json.dumps(dict(ready, duration=3)))
                with self.assertRaisesRegex(ValueError, "wrong long profile"):
                    report.inspect(directory, pin, 3)
                (directory / "benchmark.json").write_text(json.dumps(dict(bench, seconds=3)))
                with self.assertRaisesRegex(ValueError, "truncated"):
                    report.inspect(directory, pin, 3)
                with (directory / "transactions.jsonl").open("a") as stream:
                    for i in (4, 5):
                        print(json.dumps(slot(i, Hash="", Fee=0)), file=stream)
                result = report.inspect(directory, pin, 3)
                self.assertEqual((result["window_seconds"], result["unsent"]), (3, 4))
                self.assertFalse(result["accepted"])
            for name, data in filenames.items():
                (directory / name).write_text(data)
            for other in (pin.upper(), "0" * 64, ""):
                with self.assertRaises(ValueError):
                    report.inspect(directory, other)
            with self.assertRaisesRegex(ValueError, "index profile"):
                report.inspect(directory, pin, resident_index=True)
            (directory / "events.jsonl").write_text(json.dumps(dict(ready, resident_index=True)))
            with self.assertRaisesRegex(ValueError, "index profile"):
                report.inspect(directory, pin)
            (directory / "benchmark.json").write_text(json.dumps(dict(bench, resident_index=True)))
            result = report.inspect(directory, pin, resident_index=True)
            self.assertTrue(result["resident_index"])
            self.assertFalse(result["accepted"])
            with self.assertRaisesRegex(ValueError, "journal"):
                report.inspect(directory, pin, resident_index=True, packed_journal=True)
            (directory / "events.jsonl").write_text(json.dumps(dict(ready, resident_index=True, packed_journal=True)))
            with self.assertRaisesRegex(ValueError, "journal"):
                report.inspect(directory, pin, resident_index=True)
            result = report.inspect(directory, pin, resident_index=True, packed_journal=True)
            self.assertTrue(result["packed_journal"])
            self.assertFalse(result["accepted"])
            profile = dict(resident_index=True, packed_journal=True)
            self.assertNotIn("trim_observer_wal_requested", result)
            self.assertNotIn("height_journal", result)
            height = dict(profile, height_journal=True)
            with self.assertRaisesRegex(ValueError, "height journal"):
                report.inspect(directory, pin, **height)
            initial = json.dumps(dict(ready, **height)) + "\n"
            events = directory / "events.jsonl"
            for kind in ("load", "replica", "cold_replica"):
                events.write_text(initial + json.dumps(dict(kind=kind, **height)) + "\n" + '{"kind":')
                result = report.inspect(directory, pin, **height)
                self.assertIs(result["height_journal"], True)
                self.assertFalse(result["accepted"] or result["signed_replay"])
                with self.assertRaisesRegex(ValueError, "height journal"):
                    report.inspect(directory, pin, **profile)
                events.write_text(initial + json.dumps(dict(kind=kind, **profile)))
                with self.assertRaisesRegex(ValueError, "height journal"):
                    report.inspect(directory, pin, **height)
            events.write_text('{"height_journal":true,' + initial[1:])
            with self.assertRaisesRegex(ValueError, "duplicate JSON"):
                report.inspect(directory, pin, **height)
            for marker in (False, None, 1, "true", True):
                event = dict(ready, **profile, trim_observer_wal=marker)
                (directory / "events.jsonl").write_text(json.dumps(event))
                if marker is not True:
                    with self.assertRaisesRegex(ValueError, "observer WAL profile"):
                        report.inspect(directory, pin, **profile, trim_observer_wal=True)
                    continue
                with self.assertRaisesRegex(ValueError, "observer WAL profile"):
                    report.inspect(directory, pin, **profile)
                result = report.inspect(directory, pin, **profile, trim_observer_wal=True)
                self.assertTrue(result["trim_observer_wal_requested"])
                self.assertNotIn("trim_observer_wal", result)
                self.assertFalse(result["accepted"])
            (directory / "events.jsonl").write_text(json.dumps(dict(ready, resident_index=True)))
            with self.assertRaisesRegex(ValueError, "index profile"):
                report.inspect(directory, pin)
            for name in ("events.jsonl", "benchmark.json"):
                (directory / name).write_text(filenames[name])
            for name, bad in [
                    ("run-status.json", '{"outcome":"passed"}'),
                    ("run-status.json", '{"outcome":"passed","outcome":"incomplete"}'),
                    ("events.jsonl", json.dumps(dict(ready, manifest_sha256="1" * 64))),
                    ("events.jsonl", json.dumps(dict(ready, policy="fee"))),
                    ("events.jsonl", json.dumps(dict(ready, cold_restart=1))),
                    ("benchmark.json", json.dumps(dict(bench, rate=110))),
                    ("benchmark.json", json.dumps(dict(bench, elapsed_us=True))),
                    ("transactions.jsonl", " " * 1025 + filenames["transactions.jsonl"])]:
                (directory / name).write_text(bad)
                with self.subTest(name=name), self.assertRaises(ValueError):
                    report.inspect(directory, pin)
                (directory / name).write_text(filenames[name])
            (directory / "manifest.bin").write_bytes(manifest + b"X")
            with self.assertRaises(ValueError):
                report.inspect(directory, pin)


if __name__ == "__main__":
    unittest.main()
