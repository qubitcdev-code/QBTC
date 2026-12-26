#!/usr/bin/env python3
"""Validate the disposable QNR2 benchmark harness without starting Docker."""
from argparse import Namespace
from hashlib import sha256
import io
import json
from pathlib import Path
import subprocess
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

    def test_ordered_replica(self):
        root, chain = "a"*64, "bc"*32
        report = dict(height=51, app_hash=root, journal_chain=chain)
        legacy = dict(height=51, app_hash=root)
        checkpoint = f"durable=58 verified=51 root={root}"
        receipt = checkpoint + " journal=" + chain
        self.assertEqual(bench.check_replica(receipt, report, ordered=True),
                         dict(result=checkpoint, journal_chain=chain))
        self.assertEqual(bench.check_replica(checkpoint, legacy), dict(result=checkpoint))
        for suffix in ("", " journal=", " journal=" + chain.upper(), " journal=" + chain[1:],
                       " journal=" + chain + "0", " journal=" + root, "  journal=" + chain,
                       " journal=" + chain + " journal=" + chain, " journal=" + chain + "\nextra"):
            with self.subTest(suffix=suffix), self.assertRaises(RuntimeError):
                bench.check_replica(checkpoint + suffix, report, ordered=True)
        for text, data, ordered in ((receipt, legacy, True), (receipt, legacy, False),
                                    (checkpoint, report, False), (receipt, report, False)):
            with self.assertRaises(RuntimeError):
                bench.check_replica(text, data, ordered=ordered)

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
                        (home / "data").mkdir()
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


class Sustained(unittest.TestCase):
    def test_cli(self):
        with tempfile.TemporaryDirectory() as temp:
            args = ["benchmark", "--node", "node", "--load", "load", "--evidence", str(Path(temp) / "out")]
            for bad in (["--sustain", "--seconds", "300", "--cold-restart"],
                        ["--rate", "100", "--target-tps", "200"],
                        ["--sustain", "--target-tps", "220"],
                        ["--sustain", "--target-tps", "200", "--policy", "fair"],
                        ["--sustain", "--target-tps", "200", "--seconds", "300"],
                        ["--sustain", "--target-tps", "200", "--seconds", "300", "--compact-validators"],
                        ["--sustain", "--target-tps", "200", "--seconds", "30", "--trim-observer-wal"],
                        ["--sustain", "--target-tps", "200", "--seconds", "300", "--compact-validators",
                         "--trim-observer-wal"],
                        ["--sustain", "--target-tps", "200", "--seconds", "7200", "--compact-validators",
                         "--cold-restart"],
                        ["--rate", "100", "--resident-index"],
                        ["--rate", "100", "--packed-journal"],
                        ["--rate", "100", "--resident-index", "--packed-journal", "--height-journal"],
                        ["--sustain", "--height-journal"],
                        ["--sustain", "--resident-index", "--height-journal"],
                        ["--sustain", "--packed-journal", "--height-journal"],
                        ["--sustain", "--resident-index", "--packed-journal", "--height-journal", "--height-journal"],
                        ["--sustain", "--seconds", "300", "--compact-validators", "--trim-observer-wal"],
                        ["--sustain", "--seconds", "1800"], ["--sustain", "--seconds", "1800", "--compact-validators"],
                        ["--rate", "100", "--seconds", "1800", "--compact-validators", "--cold-restart"],
                        ["--sustain", "--seconds", "1800", "--compact-validators", "--cold-restart", "--policy", "fair"],
                        ["--sustain", "--seconds", "7200", "--compact-validators"],
                        ["--rate", "100", "--seconds", "7200", "--compact-validators", "--cold-restart"],
                        ["--sustain", "--seconds", "7200", "--compact-validators", "--cold-restart", "--policy", "fair"],
                        ["--sustain", "--compact-validators"], ["--rate", "100", "--compact-validators"],
                        ["--sustain", "--seconds", "5"], ["--sustain", "--policy", "fair"],
                        ["--rate", "100", "--seconds", "300"], ["--sustain", "--rate", "100"]):
                with patch("sys.argv", args + bad), patch("sys.stderr", io.StringIO()), self.assertRaises(SystemExit):
                    bench.main()
            with patch("sys.argv", args + ["--sustain", "--seconds", "300"]), patch.object(bench.os, "umask"), \
                    patch.object(bench.shutil, "disk_usage", return_value=Namespace(free=12 << 30)), \
                    patch.object(bench, "run") as run:
                bench.main()
            cfg = run.call_args.args[0]
            self.assertEqual((cfg.sustain, cfg.rate, cfg.seconds, cfg.policy), (True, 110, 300, "fifo"))
            self.assertFalse(cfg.resident_index)
            args[-1] = str(Path(temp) / "resident")
            with patch("sys.argv", args + ["--sustain", "--resident-index"]), patch.object(bench.os, "umask"), \
                    patch.object(bench.shutil, "disk_usage", return_value=Namespace(free=12 << 30)), \
                    patch.object(bench, "run") as run:
                bench.main()
            self.assertTrue(run.call_args.args[0].resident_index)
            args[-1] = str(Path(temp) / "height")
            flags = ["--sustain", "--resident-index", "--packed-journal", "--height-journal"]
            with patch("sys.argv", args + flags), patch.object(bench.os, "umask"), \
                    patch.object(bench.shutil, "disk_usage", return_value=Namespace(free=12 << 30)), \
                    patch.object(bench, "run") as run:
                bench.main()
            self.assertTrue(run.call_args.args[0].height_journal)

    def test_long_status(self):
        with tempfile.TemporaryDirectory() as temp:
            for seconds, success in ((1800, True), (1800, False), (7200, True), (7200, False)):
                evidence = Path(temp) / f"{seconds}-{success}"
                args = ["benchmark", "--node", "node", "--load", "load", "--evidence", str(evidence),
                        "--sustain", "--seconds", str(seconds), "--compact-validators", "--cold-restart"]
                status = evidence / "run-status.json"

                def exercise(cfg, _):
                    self.assertEqual((cfg.rate, cfg.seconds, cfg.policy), (110, seconds, "fifo"))
                    self.assertEqual(json.loads(status.read_text()), {"outcome": "incomplete"})
                    if not success:
                        raise RuntimeError("simulated failure")

                with patch("sys.argv", args), patch.object(bench.os, "umask"), \
                        patch.object(bench.shutil, "disk_usage", return_value=Namespace(free=24 << 30)), \
                        patch.object(bench, "run", side_effect=exercise):
                    if success:
                        bench.main()
                    else:
                        with self.assertRaisesRegex(RuntimeError, "simulated"):
                            bench.main()
                self.assertEqual(json.loads(status.read_text()), {"outcome": "passed" if success else "incomplete"})

    def test_long_reserves(self):
        for minimum in (512 << 20, 1 << 30, 2 << 30, 4 << 30):
            with patch.object(Path, "read_text", return_value=f"MemAvailable: {minimum//1024} kB"):
                self.assertEqual(bench.check_memory(minimum), minimum)
                with self.assertRaisesRegex(RuntimeError, "reserve"):
                    bench.check_memory(minimum+1)
        with patch.object(Path, "read_text", return_value="MemFree: 1000000 kB"), \
                self.assertRaisesRegex(RuntimeError, "missing guest memory"):
            bench.check_memory(1)
        with patch.object(bench.subprocess, "check_output", return_value="ext2/ext3\nxfs\n"):
            bench.check_storage("work", "/docker")

    def test_disk_and_pressure_counters(self):
        diskstats = "252 0 vda 1 2 300 4 5 6 700 8 9 10 11\n252 1 vda1 0 0 1 0 0 0 1 0 0 0 0"
        pressure = "some avg10=0.1 total=400\nfull avg10=0.0 total=40\n"
        with patch.object(Path, "read_text", side_effect=[diskstats, pressure]):
            self.assertEqual(bench.sample_io("vda"),
                             dict(device="vda", read_sectors=300, written_sectors=700, some_us=400, full_us=40))
        with patch.object(Path, "read_text", return_value=diskstats), self.assertRaisesRegex(RuntimeError, "disk"):
            bench.sample_io("vdb")
        with patch.object(Path, "read_text", side_effect=[diskstats, "some total=50"]), \
                self.assertRaisesRegex(RuntimeError, "pressure"):
            bench.sample_io("vda")
        for filesystems in ("ext2/ext3\n", "tmpfs\nxfs\n", "ext2/ext3\nramfs\n"):
            with patch.object(bench.subprocess, "check_output", return_value=filesystems), \
                    self.assertRaisesRegex(RuntimeError, "disk-backed"):
                bench.check_storage("work", "/docker")

    def test_completed_log_retry(self):
        timeout = subprocess.TimeoutExpired(["docker", "logs"], 15, output=b"partial")
        for second, failure, now in [
                ("complete", None, 2),
                (timeout, subprocess.TimeoutExpired, 2),
                ("too late", RuntimeError, 3),
                (RuntimeError("failed"), RuntimeError, 2)]:
            with self.subTest(second=second), patch.object(bench, "docker", side_effect=[timeout, second]) as docker, \
                    patch.object(bench.time, "monotonic", side_effect=[1, now]):
                checked = []
                if failure is None:
                    self.assertEqual(bench.completed_logs("done", 3, lambda: checked.append(1)), "complete")
                else:
                    with self.assertRaises(failure):
                        bench.completed_logs("done", 3, lambda: checked.append(1))
                self.assertEqual(checked, [1])
                self.assertEqual(docker.call_count, 1 if now == 3 else 2)
                for call in docker.call_args_list:
                    self.assertEqual(call.args, ("logs", "done"))
                    self.assertEqual(call.kwargs, {"timeout": 15})
        with patch.object(bench, "docker", side_effect=RuntimeError("failed")) as docker, \
                patch.object(bench.time, "monotonic", return_value=1), self.assertRaisesRegex(RuntimeError, "failed"):
            try:
                bench.completed_logs("done", 3, lambda: self.fail("unexpected retry"))
            finally:
                self.assertEqual(docker.call_count, 1)

    def test_disk_reserve(self):
        for minimum in (3, 4, 6, 12, 24, 80):
            required = minimum << 30
            with patch.object(bench.subprocess, "check_output") as df, patch.object(bench.shutil, "disk_usage") as work:
                df.return_value = f"Avail\n{required}"
                work.return_value = Namespace(free=required)
                self.assertEqual(bench.check_space("work", "/docker", minimum), required)
                for local, engine in ((required-1, required), (required, required-1)):
                    work.return_value = Namespace(free=local)
                    df.return_value = str(engine)
                    with self.assertRaisesRegex(RuntimeError, "GiB free"):
                        bench.check_space("work", "/docker", minimum)

    def simulate(self, seconds=30, fault=None, expected=None, compact=False, collected=False, resident=False,
                 cold=False, packed=False, trim=False, high=False, height_journal=False):
        with tempfile.TemporaryDirectory() as temp, patch("sys.stdout", io.StringIO()) as output:
            work = Path(temp).resolve()
            evidence = work / "out"
            evidence.mkdir()
            binary = work / "fixture"
            binary.touch()
            long_run = seconds in (1800, 7200) or high
            two_hours = seconds == 7200
            args = Namespace(node=binary, load=binary, evidence=evidence, rate=220 if high else 110,
                             seconds=seconds, target_tps=200 if high else None,
                             policy="fifo", sustain=True, compact_validators=compact, resident_index=resident,
                             cold_restart=cold or fault == "audit" or (long_run and seconds != 30), packed_journal=packed,
                             trim_observer_wal=trim, height_journal=height_journal)
            profile = {"resident_index": True} if resident else {}
            if trim:
                profile["trim_observer_wal"] = True
            markers = dict(target_tps=200, lanes=2048) if high else {}
            mode = "sustain-resident" if resident else "sustain"
            replica = "replica-resident" if resident else "replica"
            if packed:
                replica += "-packed"
                profile["packed_journal"] = True
            if height_journal:
                replica = "replica-resident-packed-height"
                profile["height_journal"] = True
            if high:
                replica += "-ordered"
            root, pin = "a" * 64, sha256(b"coordinator").hexdigest()
            chain = "bc" * 32
            ordered = dict(journal_chain=chain) if high else {}
            record = dict(height=51, app_hash=root, **ordered)
            if fault == "height-replay":
                record["height_journal"] = True
            if fault == "missing-chain":
                del record["journal_chain"]
            if fault == "unexpected-chain":
                record["journal_chain"] = chain
            report = json.dumps(record)
            calls, scratch = [], set()
            now = 0
            free = (80 if two_hours else 24 if long_run else 12) << 30
            if high:
                free = {30: 6, 300: 16, 1800: 40}[seconds] << 30
            free -= int(fault == "initial")
            floor = (6 if two_hours else 5 if high and seconds == 1800 else 3) << 30
            running = iter(["true", "collected", "false"] if collected else ["true", "false"])
            wallet = work / "homes" / "coordinator"

            def docker(*parts, **options):
                nonlocal now, free
                calls.append(parts)
                if parts[0] == "info":
                    return "/docker"
                if parts[:2] == ("network", "create"):
                    self.assertIn("--internal", parts)
                    return "private-network"
                if parts[0] == "run":
                    self.assertEqual(parts.count("--height-journal"), int(height_journal and "init" in parts))
                    volume, = [v for v in parts if isinstance(v, str) and v.endswith(":/tmp")]
                    self.assertNotIn(volume, scratch)
                    scratch.add(volume)
                    self.assertNotIn("-p", parts)
                if "init" in parts:
                    self.assertEqual("--compact-validators" in parts, compact)
                    self.assertEqual("--resident-index" in parts, resident)
                    self.assertEqual("--packed-journal" in parts, packed)
                    self.assertNotIn("--trim-observer-wal", parts)
                    self.assertEqual(parts[-2:], ("--bench-grants", 2048 if high else 1024))
                    wallet.mkdir(parents=True)
                    (wallet / "manifest.bin").write_bytes(b"coordinator")
                    for i in range(5):
                        home = wallet.parent / f"node{i}"
                        home.mkdir()
                        (home / "qnr2.json").write_text(json.dumps({"Validator": str(i)}))
                        (home / "data").mkdir()
                if "start" in parts and parts[0] == "run":
                    self.assertIn("--throughput", parts)
                    self.assertNotIn("--resident-index", parts)
                    self.assertNotIn("--packed-journal", parts)
                    self.assertEqual(parts.count("--trim-observer-wal"),
                                     int(trim and f"{wallet.parent}/node4:/home" in parts))
                if long_run and parts[0] == "stop":
                    self.assertEqual(parts[1:3], ("-t", 45))
                    self.assertEqual(options["timeout"], 270)
                if "sustain" in parts or "sustain-resident" in parts:
                    live = (mode, "/out", "/keys", bench.SUBNET, seconds) + ((200,) if high else ())
                    self.assertEqual(parts[-len(live):], live)
                    self.assertIn(f"{wallet}:/keys:ro", parts)
                    self.assertIn(f"Pinned manifest SHA-256 {pin}", output.getvalue())
                    (evidence / "started").write_text("2026-01-02T03:04:05Z")
                    (evidence / "blocks.jsonl").write_text("{}\n")
                    (evidence / "transactions.jsonl").write_text("{}\n")
                    (evidence / "report.json").write_text(report)
                    meta = {"rate": args.rate, "seconds": seconds, **markers}
                    if resident:
                        meta["resident_index"] = True
                    if fault == "journal":
                        meta["packed_journal"] = True
                    if fault == "height-driver":
                        meta["height_journal"] = False
                    if fault == "observer":
                        meta["trim_observer_wal"] = True
                    if fault == "index":
                        meta["resident_index"] = not resident
                    (evidence / "benchmark.json").write_text(json.dumps(meta))
                    if fault == "oversized":
                        (evidence / "benchmark.json").write_bytes(b"[" * 1025)
                    if fault == "empty":
                        (evidence / "transactions.jsonl").write_bytes(b"")
                    if fault == "manifest":
                        (evidence / "manifest.bin").write_bytes(b"changed")
                    if fault == "event":
                        path = evidence / "events.jsonl"
                        path.write_text(path.read_text().replace(pin, "b" * 64))
                    if fault == "reserve":
                        free = floor - 1
                if "history" in parts or "observer-history" in parts:
                    self.assertIn("--network=none", parts)
                    self.assertTrue(any(str(v).endswith(":/data:ro") for v in parts))
                    self.assertEqual("observer-history" in parts, trim and f"{wallet.parent}/node4/data:/data:ro" in parts)
                    return "observer-check" if "observer-history" in parts else "history-check"
                if parts == ("logs", "observer-check") and fault == "duplicate":
                    return '{"hashes":[], "tip":52, "tx_search":{"count":1, "count":2}}'
                if parts in (("logs", "history-check"), ("logs", "observer-check")):
                    return '{"hashes":[], "tip":52}'
                if parts[:3] == ("inspect", "--format", "{{.State.StartedAt}}") and parts[-1].endswith("-4"):
                    return "2026-01-02T03:04:05.123456789Z"
                if parts[:3] == ("logs", "--since", "2026-01-02T03:04:05.123456789Z") and parts[3].endswith("-4"):
                    self.assertTrue(trim)
                    receipt = "qnr2-observer-wal height=52 segments=2"
                    return {"absent": "", "repeated": receipt + "\n" + receipt,
                            "stale": receipt.replace("52", "51")}.get(fault, receipt)
                if "verify-sustain" in parts or replica in parts:
                    self.assertIn(f"{evidence}:/out:ro", parts)
                    self.assertIn("--network=none", parts)
                    if "verify-sustain" in parts:
                        expected_args = (seconds, 200, pin) if high else (seconds, pin) if two_hours else (seconds,)
                        self.assertEqual(parts[-len(expected_args):], expected_args)
                    return "replay" if "verify-sustain" in parts else "replica-check"
                if parts[0] == "inspect":
                    if parts[-1].endswith("-load"):
                        state = next(running)
                        if state == "collected":
                            if long_run:
                                now = seconds + 1
                            (evidence / "collected").touch()
                            return "true"
                        if long_run and collected and state == "false":
                            now += (3601 if two_hours else 901) if fault == "overrun" else (3599 if two_hours else 400)
                        if state == "false" and fault == "late":
                            now += seconds + 361
                        return state
                    return "false"
                if parts[0] == "wait":
                    if fault == "audit" and parts[1].endswith("-load"):
                        return "1"
                    if len(parts) == 6:
                        return "0\n0\n137\n0\n0" if fault == "dirty" else "0\n0\n0\n0\n0"
                    return "0"
                if parts == ("logs", "replay"):
                    if fault == "timeout":
                        now += 7201 if two_hours else 1801
                    elif two_hours:
                        now += 7199
                    free = floor - int(fault == "residual")
                    digest = "b" * 64 if fault == "pin" else pin
                    if fault == "extra":
                        digest += "0"
                    body = "{}" if fault == "report" else report
                    if fault == "replay-order":
                        body = report.replace(chain, "d"*64)
                    return f"manifest_sha256={digest}\n{body}"
                if parts == ("logs", "replica-check"):
                    receipt = f"durable=52 verified=51 root={root}"
                    if high and fault != "missing-suffix":
                        different = fault == "cold-order" and any(c[0] == "start" for c in calls)
                        receipt += " journal=" + (root if different else chain)
                    return receipt
                if parts[0] == "ps":
                    return "owned"
                return ""

            with patch("check_qnr2_sustained.check", return_value=dict(**profile, **ordered)) as check, \
                    patch.object(bench, "docker", side_effect=docker), patch.object(bench, "wait_ready", return_value=[53]*5), \
                    patch.object(bench, "measure", side_effect=lambda *_: sample(4096)), patch.object(bench.time, "sleep"), \
                    patch.object(bench, "heights", return_value=[56]*5), patch.object(bench, "check_storage"), \
                    patch.object(bench, "work_disk", return_value="vda"), \
                    patch.object(bench, "sample_io", return_value={"device": "vda"}), \
                    patch.object(bench, "check_memory", return_value=4 << 30) as memory, \
                    patch.object(bench.time, "monotonic", side_effect=lambda: now), \
                    patch.object(bench.shutil, "disk_usage", side_effect=lambda _: Namespace(free=free)), \
                    patch.object(bench.subprocess, "check_output", return_value=str(free)):
                if expected:
                    with self.assertRaisesRegex(ValueError if fault == "duplicate" else RuntimeError, expected):
                        bench.run(args, work)
                else:
                    bench.run(args, work)
            if fault == "initial":
                self.assertTrue(all(c[0] == "info" for c in calls))
                return
            self.assertIn(("rm", "-f", "owned"), calls)
            self.assertIn(("network", "rm", "private-network"), calls)
            self.assertEqual((evidence / "summary.json").exists(), not fault)
            if fault == "audit":
                self.assertTrue((evidence / "collected").exists())
                self.assertEqual(sum(c[0] == "stop" for c in calls), 1)
                self.assertFalse(any("verify-sustain" in c or c[0] == "start" for c in calls))
                self.assertFalse((evidence / "cold.json").exists())
                self.assertFalse((evidence / "resources.json").exists())
            if fault:
                if fault in ("oversized", "empty"):
                    self.assertFalse(any("verify-sustain" in call for call in calls))
                check.assert_not_called()
                return
            if collected:
                stops = [i for i, call in enumerate(calls) if call[0] == "stop"]
                joined = next(i for i, call in enumerate(calls) if call[0] == "wait" and call[1].endswith("-load"))
                self.assertEqual(len(stops), 2 if args.cold_restart else 1)
                self.assertLess(stops[0], joined)
                if long_run and args.cold_restart:
                    names = calls[stops[0]][3:]
                    self.assertEqual(len(names), 5)
                    self.assertEqual(calls[stops[1]][3:], names)
                    start = calls.index(("start", *names))
                    self.assertLess(joined, start)
                    self.assertLess(start, stops[1])
                    events = [json.loads(line) for line in (evidence / "events.jsonl").read_text().splitlines()]
                    self.assertEqual([e["kind"] for e in events if e["kind"] != "stats"],
                                     ["ready", "load", "finished", "shutdown"] + ["replica"]*5 +
                                     ["cold_start", "cold_stopped"] + ["cold_replica"]*5 + ["limits"])
            extra = {"manifest_pin": pin} if two_hours or high else {}
            if high:
                extra["target_tps"] = 200
            if compact:
                check.assert_called_once_with(evidence, seconds, compact=True, cold=args.cold_restart, **extra, **profile)
                self.assertEqual(len(json.loads((evidence / "compact.json").read_text())), 5)
            else:
                check.assert_called_once_with(evidence, seconds, **extra, **profile)
            self.assertEqual(sum(replica in c for c in calls), 10 if args.cold_restart else 5)
            self.assertEqual(sum("observer-history" in c for c in calls), 2 if trim else 0)
            if args.cold_restart:
                record = json.loads((evidence / "cold.json").read_text())
                self.assertEqual(len(record["tails"]), 5 if trim else 4)
                if trim:
                    self.assertEqual([t["node"] for t in record["tails"]], list(range(5)))
                    self.assertEqual(record["tails"][4]["startup"], dict(height=52, segments=2))
                else:
                    self.assertTrue(all("node" not in t for t in record["tails"]))
            self.assertEqual(sum("verify-sustain" in c for c in calls), 1)
            events = [json.loads(line) for line in (evidence / "events.jsonl").read_text().splitlines()]
            for event in events:
                reopened = event["kind"] in ("replica", "cold_replica")
                if reopened:
                    self.assertEqual(event["result"], f"durable=52 verified=51 root={root}")
                if high and reopened:
                    self.assertEqual(event["journal_chain"], chain)
                else:
                    self.assertNotIn("journal_chain", event)
                if event["kind"] in ("ready", "load", "replica", "cold_replica"):
                    self.assertIs(event.get("resident_index", False), resident)
                    self.assertIs(event.get("packed_journal", False), packed)
                    self.assertIs(event.get("height_journal"), True if height_journal else None)
                    self.assertEqual("height_journal" in event, height_journal)
                    self.assertIs(event.get("trim_observer_wal", False), trim)
                    for key, value in markers.items():
                        self.assertEqual(event[key], value)
                if event["kind"] == "stats" and high:
                    self.assertEqual(event["io"]["device"], "vda")
            resources = json.loads((evidence / "resources.json").read_text())
            self.assertNotIn("journal_chain", resources)
            self.assertEqual(json.loads((evidence / "summary.json").read_text()), dict(**profile, **ordered))
            for key, value in markers.items():
                self.assertEqual(resources[key], value)
            self.assertIs(resources.get("resident_index", False), resident)
            self.assertIs(resources.get("packed_journal", False), packed)
            self.assertEqual("height_journal" in resources, height_journal)
            self.assertIs(resources.get("height_journal", False), height_journal)
            self.assertIs(resources.get("trim_observer_wal", False), trim)
            self.assertEqual(resources["manifest_sha256"], pin)
            self.assertEqual(resources["min_free_bytes"], floor)
            if long_run:
                self.assertEqual(events[-1]["kind"], "limits")
                large = two_hours or (high and seconds == 1800)
                self.assertEqual(resources["min_available_bytes"], 4 << 30)
                self.assertEqual(memory.call_args_list[0].args, ((4 if large else 2) << 30,))
                self.assertTrue(all(call.args == ((1 << 30 if large else 512 << 20),)
                                    for call in memory.call_args_list[1:]))

    def test_observer_wal(self):
        self.simulate(300, compact=True, cold=True, collected=True, trim=True)
        self.simulate(300, compact=True, cold=True, collected=True, packed=True, trim=True)
        self.simulate(1800, compact=True, collected=True, resident=True, trim=True)
        self.simulate(7200, compact=True, collected=True, resident=True, packed=True, trim=True)
        self.simulate(300, compact=True, cold=True, trim=True, fault="observer", expected="wrong workload profile")
        self.simulate(300, compact=True, cold=True, trim=True, fault="duplicate", expected="duplicate JSON")
        for fault in ("absent", "repeated", "stale"):
            self.simulate(300, compact=True, cold=True, trim=True, fault=fault, expected="startup receipt")
        with patch.object(bench, "docker") as docker, self.assertRaisesRegex(RuntimeError, "cold recovery"):
            bench.run(Namespace(seconds=300, sustain=True, compact_validators=True, trim_observer_wal=True), None)
        docker.assert_not_called()

    def test_combined_cold_storage(self):
        self.simulate(300, compact=True, cold=True, collected=True, resident=True, packed=True, trim=True)

    def test_height_journal(self):
        storage = dict(resident=True, packed=True, height_journal=True)
        self.simulate(**storage)
        self.simulate(300, high=True, compact=True, cold=True, collected=True, trim=True, **storage)
        self.simulate(fault="height-driver", expected="wrong workload profile", **storage)
        self.simulate(fault="height-replay", expected="plain journal", **storage)
        for resident, packed in ((False, False), (False, True), (True, False)):
            args = Namespace(sustain=True, height_journal=True, resident_index=resident, packed_journal=packed)
            with patch.object(bench, "docker") as docker, self.assertRaisesRegex(RuntimeError, "height-journal"):
                bench.run(args, None)
            docker.assert_not_called()

    def test_high_rate_storage(self):
        self.simulate(30, high=True, collected=True, resident=True, packed=True)
        self.simulate(300, high=True, compact=True, cold=True, collected=True, packed=True)
        for seconds in (300, 1800):
            with self.subTest(seconds=seconds):
                self.simulate(seconds, high=True, compact=True, cold=True, collected=True,
                              resident=True, packed=True, trim=True)

    def test_ordered_replica_failures(self):
        self.simulate(fault="unexpected-chain", expected="wrong replay journal chain")
        for fault, reason in (("missing-chain", "wrong replay journal chain"),
                              ("replay-order", "wrong replay report"),
                              ("missing-suffix", "wrong durable checkpoint"),
                              ("cold-order", "wrong replica journal chain")):
            with self.subTest(fault=fault):
                self.simulate(300, high=True, compact=True, cold=True, collected=True, packed=True,
                              fault=fault, expected=reason)

    def test_high_rate_profiles(self):
        for seconds in (30, 300, 1800):
            for resident in (False, True):
                with self.subTest(seconds=seconds, resident=resident):
                    self.simulate(seconds, compact=seconds != 30, collected=True, resident=resident, high=True)
        for fault, reason in (("initial", "40 GiB free"), ("residual", "5 GiB free"),
                              ("oversized", "invalid size for benchmark"), ("empty", "invalid size for transactions"),
                              ("missing", "missing signed successors"), ("overrun", "benchmark timeout"),
                              ("dirty", "unclean node shutdown"), ("pin", "replay manifest"),
                              ("index", "wrong workload profile"), ("timeout", "offline replay timeout")):
            with self.subTest(fault=fault):
                self.simulate(1800, fault=fault, expected=reason, compact=True, high=True, collected=fault != "missing")

    def test_two_hours(self):
        self.simulate(7200, compact=True, collected=True)
        for fault, reason in (("initial", "80 GiB free"), ("residual", "6 GiB free"),
                              ("missing", "missing signed successors"), ("overrun", "benchmark timeout"),
                              ("dirty", "unclean node shutdown"), ("pin", "replay manifest"),
                              ("timeout", "offline replay timeout")):
            with self.subTest(fault=fault):
                self.simulate(7200, fault=fault, expected=reason, compact=True, collected=fault != "missing")

    def test_long_profile(self):
        self.simulate(1800, compact=True, collected=True)
        self.simulate(1800, fault="missing", expected="missing signed successors", compact=True)
        self.simulate(1800, fault="overrun", expected="benchmark timeout", compact=True, collected=True)
        self.simulate(1800, fault="dirty", expected="unclean node shutdown", compact=True, collected=True)

    def test_sustained_profiles(self):
        for seconds in (30, 300):
            with self.subTest(seconds=seconds):
                self.simulate(seconds=seconds)

    def test_packed_profiles(self):
        self.simulate(30, packed=True)
        self.simulate(300, packed=True, compact=True, cold=True)
        self.simulate(1800, packed=True, resident=True, compact=True, collected=True)
        self.simulate(7200, packed=True, resident=True, compact=True, collected=True)
        self.simulate(30, packed=True, fault="journal", expected="wrong workload profile")

    def test_resident_profiles(self):
        self.simulate(30, resident=True)
        self.simulate(300, compact=True, resident=True)
        self.simulate(300, compact=True, collected=True, resident=True, cold=True)
        self.simulate(1800, compact=True, collected=True, resident=True)
        self.simulate(7200, compact=True, collected=True, resident=True)
        for resident in (False, True):
            self.simulate(30, fault="index", expected="wrong workload profile", resident=resident)

    def test_restart_stopped_containers(self):
        nodes = [f"n{i}" for i in range(5)]
        tips = [dict(tip=100+i) for i in range(5)]
        with tempfile.TemporaryDirectory() as tmp:
            evidence = Path(tmp)
            homes = [evidence / "homes" / name for name in nodes]
            audit = []

            def exercise(last, returncode):
                with patch.object(bench, "heights", side_effect=[[105]*5, [107]*5]), \
                        patch.object(bench, "docker", side_effect=["", "", returncode]) as docker, \
                        patch.object(bench.time, "monotonic_ns", side_effect=[0, 1, last]), \
                        patch.object(bench.time, "sleep"):
                    bench.restart_compact(nodes, homes, tips, evidence, lambda: None,
                                          lambda i, kind: audit.append((i, kind)))
                    self.assertEqual(docker.call_args_list[0].args, ("start", *nodes))
                    self.assertEqual(docker.call_args_list[1].args, ("stop", "-t", 20, *nodes))

            with self.assertRaisesRegex(RuntimeError, "recovery timeout"):
                exercise(600_000_000_001, "")
            with self.assertRaisesRegex(RuntimeError, "unclean cold"):
                exercise(5, "0\n0\n1\n0\n0")
            self.assertFalse((evidence / "cold.json").exists())
            exercise(5, "0\n0\n0\n0\n0")
            self.assertEqual(audit, [(i, "cold_replica") for i in range(5)])
            record = json.loads((evidence / "cold.json").read_text())
            self.assertEqual(record["heights"], [107]*5)
            self.assertEqual(record["elapsed_ns"], 5)

    def test_stop_before_driver_audit(self):
        self.simulate(seconds=300, compact=True, collected=True)
        self.simulate(seconds=300, compact=True, collected=True, fault="late", expected="benchmark timeout")
        self.simulate(seconds=300, compact=True, collected=True, fault="audit", expected="driver failed")

    def test_sustained_compact(self):
        self.simulate(seconds=300, compact=True)

    def test_failed_gates(self):
        for fault, reason in (("manifest", "changed evidence"), ("event", "recorded manifest"),
                              ("pin", "replay manifest"), ("extra", "replay manifest"),
                              ("report", "replay report"), ("dirty", "unclean node shutdown"),
                              ("reserve", "3 GiB free"), ("residual", "3 GiB free"),
                              ("late", "benchmark timeout"), ("timeout", "offline replay timeout")):
            with self.subTest(fault=fault):
                self.simulate(fault=fault, expected=reason)


if __name__ == "__main__":
    unittest.main()
