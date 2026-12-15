#!/usr/bin/env python3
"""Validate the disposable QNR2 benchmark harness without starting Docker."""
from argparse import Namespace
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import qnr2_concurrent as bench


def sample(size):
    return {"heights": [10] * 5, "rss_kib": [4096] * 5, "data_bytes": [size] * 5,
            "log_bytes": [100] * 5, "usage": [f"run-{i} {i}% 3MiB / 4GiB" for i in reversed(range(5))]}


class Benchmark(unittest.TestCase):
    def test_availability(self):
        self.assertTrue(bench.healthy([4, 4, 2, 3, 4]))
        for heights in ([4] * 4, [4, 4, 4, 4, 0], [4, 4, 7, 4, 4]):
            self.assertFalse(bench.healthy(heights))

    def test_growth(self):
        results = bench.summarize([sample(4096), sample(16384), sample(8192)])
        for i, node in enumerate(results):
            self.assertEqual(node["cpu_percent"]["mean"], i)
            self.assertEqual(node["data_bytes"], {"first": 4096, "max": 16384, "last": 8192, "growth": 4096})
        broken = sample(0)
        broken["usage"][-1] = broken["usage"][0]
        with self.assertRaises(ValueError):
            bench.summarize([sample(1), broken])

    def test_replica(self):
        root = "a" * 64
        checkpoint = {"height": 51, "app_hash": root}
        bench.check_replica(f"durable=52 verified=51 root={root}", checkpoint)
        for bad in ("", f"durable=50 verified=51 root={root}", f"durable=52 verified=52 root={root}",
                    f"durable=52 verified=51 root={'b'*64}"):
            with self.assertRaises(RuntimeError):
                bench.check_replica(bad, checkpoint)

    def simulate(self, policy, fail=False):
        with tempfile.TemporaryDirectory() as temp, patch("sys.stdout", new=io.StringIO()):
            path = Path(temp)
            driver = path / "binary"
            driver.touch()
            evidence = path / "out"
            evidence.mkdir()
            work = path / "work"
            work.mkdir()
            args = Namespace(node=driver, load=driver, evidence=evidence, rate=100, seconds=30, policy=policy)
            calls = []
            root = "a" * 64
            states = iter(["true", "false"])

            def docker(*parts, **kwargs):
                calls.append(parts)
                if parts[:2] == ("network", "create"):
                    self.assertIn("--internal", parts)
                    return "private-network"
                if parts[0] == "run":
                    self.assertNotIn("-p", parts)
                    self.assertNotIn("--publish", parts)
                if "init" in parts:
                    self.assertEqual(parts[-2:], ("--bench-grants", 3000))
                    homes = work / "homes"
                    (homes / "coordinator").mkdir(parents=True)
                    (homes / "coordinator" / "manifest.bin").write_bytes(b"fixture")
                    for i in range(5):
                        home = homes / f"node{i}"
                        home.mkdir()
                        (home / "qnr2.json").write_text(json.dumps({"Validator": str(i)}))
                if "start" in parts:
                    self.assertEqual("--fair" in parts, policy == "fair")
                if "bench" in parts:
                    self.assertEqual(parts[-2:], (100, 30))
                    (evidence / "started").touch()
                    (evidence / "report.json").write_text(json.dumps({"height": 51, "app_hash": root}))
                    (evidence / "benchmark.json").write_text(json.dumps({"rate": 100, "seconds": 30}))
                if parts[0] == "inspect":
                    return next(states)
                if parts[0] == "wait":
                    return "1" if fail else "0"
                if "replica" in parts:
                    return f"durable=52 verified=51 root={root}"
                if parts[0] == "ps":
                    self.assertTrue(parts[-1].startswith("label=qbtc.qnr2.concurrent="))
                    return "owned"
                return ""

            with patch.object(bench, "check", return_value={}) as verify, patch.object(bench, "docker", side_effect=docker), patch.object(bench, "wait_ready", return_value=[53]*5), \
                    patch.object(bench, "measure", return_value=sample(4096)), patch.object(bench.time, "sleep"):
                if fail:
                    with self.assertRaisesRegex(RuntimeError, "driver failed"):
                        bench.run(args, work)
                else:
                    bench.run(args, work)
            self.assertIn(("rm", "-f", "owned"), calls)
            self.assertIn(("network", "rm", "private-network"), calls)
            self.assertEqual(len([c for c in calls if "start" in c]), 5)
            self.assertEqual((evidence / "resources.json").exists(), not fail)
            if not fail:
                verify.assert_called_once_with(evidence.resolve())
                events = [json.loads(line) for line in (evidence / "events.jsonl").read_text().splitlines()]
                self.assertEqual([e["phase"] for e in events if e["kind"] == "stats"], ["before", "running", "after"])
                self.assertEqual([e["node"] for e in events if e["kind"] == "replica"], list(range(5)))

    def test_profiles(self):
        for policy in ("fifo", "fair"):
            with self.subTest(policy=policy):
                self.simulate(policy)

    def test_failed_workload_cleanup(self):
        self.simulate("fifo", fail=True)


if __name__ == "__main__":
    unittest.main()
