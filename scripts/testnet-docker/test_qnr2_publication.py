"""Check resource publications with small synthetic controller observations."""

from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import check_qnr2_sustained as check
from qnr2_concurrent import summarize


class Publication(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name)
        (self.path / "manifest.bin").write_bytes(b"coordinator")
        self.pin = sha256(b"coordinator").hexdigest()
        names = [f"run-{i}" for i in range(5)]
        self.ready = dict(kind="ready", elapsed=0, time=1000, nodes=names, duration=300, rate=110, policy="fifo",
                          manifest_sha256=self.pin, free_bytes=12 << 30)
        self.load = dict(kind="load", elapsed=2, time=1002, seconds=300, rate=110, policy="fifo")
        self.samples = [dict(kind="stats", phase=phase, elapsed=moment, data_bytes=[4096]*5, heights=[i+1]*5,
                             usage=[name + " 2% 3MiB / 4GiB" for name in names],
                             log_bytes=[i]*5, rss_kib=[1024]*5, free_bytes=8 << 30)
                        for i, (phase, moment) in enumerate([("before", 1)] +
                            [("running", tick) for tick in range(3, 303, 10)] + [("after", 304)])]
        # The lowest observation occurred during offline verification.
        self.low = dict(kind="limits", elapsed=320, min_free_bytes=4 << 30)
        self.events = [self.ready, self.samples[0], self.load, *self.samples[1:], dict(kind="finished", elapsed=305, observed_seconds=303)]
        self.events.extend(dict(kind=kind, node=i, elapsed=306+5*k+i)
                           for k, kind in enumerate(("replica", "cold_replica")) for i in range(5))
        self.events.append(self.low)

    def test_standard_partial_publications(self):
        summary = self.path / "summary.json"
        resources = self.path / "resources.json"
        check.check_index_publication(self.path, False)
        summary.write_text(json.dumps(dict(lanes=1024, offered_tps=110)))
        check.check_index_publication(self.path, False)
        resources.write_text(json.dumps(dict(rate=110)))
        for profile, passed in (("smoke", False), ("sustained", True)):
            result = dict(profile=profile, sustained_100_tps=passed)
            summary.write_text(json.dumps(dict(**result, lanes=1024, offered_tps=110)))
            check.check_index_publication(self.path, False, result=result)
            summary.write_text(json.dumps(dict(result, sustained_100_tps=not passed)))
            with self.assertRaisesRegex(ValueError, "sustained_100_tps"):
                check.check_index_publication(self.path, False, result=result)

    def test_standalone_legacy_publication(self):
        for name in ("resources.json", "summary.json"):
            path = self.path / name
            path.write_text(json.dumps(dict(historical_counter=4)))
            check.check_index_publication(self.path, False)
            path.write_text(json.dumps(dict(historical_counter=4, target_tps=200)))
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, "target_tps"):
                check.check_index_publication(self.path, False)
            path.unlink()

    def test_benchmark_metadata_cannot_publish_success(self):
        for workload in (check.STANDARD, check.HIGH_RATE):
            for flag in ("sustained_100_tps", "sustained_200_tps"):
                for value in (True, False, None):
                    record = dict(workload.markers(), **{flag: value})
                    with self.subTest(record=record), self.assertRaisesRegex(ValueError, "throughput result"):
                        workload.check_markers(record)

    def test_standard_rejects_mixed_publications(self):
        result = dict(profile="sustained", sustained_100_tps=True)
        profile = dict(resident_index=True, packed_journal=True)
        documents = {"summary.json": dict(**result, **profile, offered_tps=110, lanes=1024),
                     "resources.json": dict(**profile, rate=110)}
        for name, document in documents.items():
            (self.path / name).write_text(json.dumps(document))
        check.check_index_publication(self.path, **profile, result=result)
        for name, document in documents.items():
            cases = dict(target_tps=[200, 100, None], sustained_200_tps=[True, False, None])
            if name == "summary.json":
                cases.update(offered_tps=[220, 110.0, "110"], lanes=[2048, 1024.0, None],
                             rate=[110], sustained_100_tps=[False, 1], profile=["pilot", "smoke"])
            else:
                cases.update(rate=[220, 110.0, "110"], lanes=[1024, 2048],
                             offered_tps=[110], sustained_100_tps=[True], profile=["sustained"])
            for key, values in cases.items():
                for value in values:
                    with self.subTest(file=name, field=key, value=value), self.assertRaisesRegex(ValueError, key):
                        (self.path / name).write_text(json.dumps(dict(document, **{key: value})))
                        check.check_index_publication(self.path, **profile, result=result)
            (self.path / name).write_text(json.dumps(document))

    def test_short_reserve_includes_offline_checks(self):
        self.assertEqual(check.short_observations(self.events, self.pin, 301_000_000, 1002),
                         dict(samples=30, min_free_bytes=4 << 30, observed_seconds=303))
        with self.assertRaises(ValueError):
            check.short_observations(self.events[:-1], self.pin, 301_000_000, 1002)
        for row, key, value in ((self.low, "min_free_bytes", 9 << 30),
                                (self.low, "min_free_bytes", (3 << 30) - 1),
                                (self.low, "min_free_bytes", float(4 << 30)),
                                (self.low, "min_available_bytes", 0),
                                (self.ready, "free_bytes", (12 << 30) - 1),
                                (self.ready, "manifest_sha256", "f"*64),
                                (self.load, "rate", 110.0),
                                (self.samples[1], "data_bytes", [4096]*4),
                                (self.samples[1], "usage", ["other-0 1% 2MiB"]*5)):
            with self.subTest(key=key, value=value), patch.dict(row, {key: value}), self.assertRaises(ValueError):
                check.short_observations(self.events, self.pin, 301_000_000, 1002)

    def test_short_samples_must_cover_the_measured_window(self):
        misplaced = [event for event in self.events[:-1] if event["kind"] != "stats"]
        for events in ([*misplaced, *self.samples, self.low],
                       [dict(e, elapsed=0) if e["kind"] == "stats" else e for e in self.events],
                       [e for e in self.events if e is not self.samples[-2]]):
            with self.assertRaises(ValueError):
                check.short_observations(events, self.pin, 301_000_000, 1002)
        for elapsed, started in ((301_000_000, 998), (305_000_000, 1002)):
            with self.assertRaises(ValueError):
                check.short_observations(self.events, self.pin, elapsed, started)

    def test_reproduce_all_observer_publications(self):
        output = self.path / "resources.json"
        for seconds in (300, 1800, 7200):
            profile = dict(trim_observer_wal=True)
            limits = dict(min_free_bytes=4 << 30)
            if seconds != 300:
                profile.update(resident_index=True, packed_journal=True)
                limits.update(min_available_bytes=1 << 30)
            observations = check.short_observations(self.events, self.pin, 301_000_000, 1002) if seconds == 300 else limits
            events = self.events if seconds == 300 else self.samples
            (self.path / "events.jsonl").write_text("".join(json.dumps(e) + "\n" for e in events))
            common = dict(height=123, app_hash="a"*64, **profile)
            result = dict(window_seconds=seconds, observations=observations, **common)
            (self.path / "summary.json").write_text(json.dumps(result))
            resources = dict(seconds=seconds, rate=110, policy="fifo", manifest_sha256=self.pin,
                             resources=summarize(self.samples), **limits, **common)

            def verify(document):
                output.write_text(json.dumps(document))
                check.check_index_publication(self.path, profile.get("resident_index", False),
                                              packed_journal=profile.get("packed_journal", False),
                                              trim_observer_wal=True, result=dict(result, diagnostics={}),
                                              manifest_pin=self.pin if seconds == 7200 else None)

            verify(resources)
            for key, bad in (("height", 124), ("app_hash", "b"*64), ("rate", 110.0), ("seconds", 30),
                             ("policy", "fair"), ("manifest_sha256", "f"*64), ("trim_observer_wal", 1),
                             ("min_free_bytes", 8 << 30), ("min_available_bytes", 2 << 30),
                             ("resources", resources["resources"][:-1])):
                with self.subTest(seconds=seconds, key=key), self.assertRaisesRegex(ValueError, "resource report"):
                    verify(dict(resources, **{key: bad}))
            with self.assertRaisesRegex(ValueError, "resource report"):
                verify(profile)
            with patch.dict(resources["resources"][0]["log_bytes"], growth=9), self.assertRaises(ValueError):
                verify(resources)


if __name__ == "__main__":
    unittest.main()
