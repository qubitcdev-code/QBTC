"""Offline tests for the explicitly selected 200 TPS confirmation profile."""

import base64
from datetime import datetime, timezone
from hashlib import sha256
import io
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import check_qnr2_sustained as check
import inspect_qnr2_interruption as interrupted
import qnr2_concurrent as driver
from test_qnr2_two_hour import NAMES, pinned_manifest, stats


PROFILE = dict(target_tps=200, lanes=2048)
HIGH = check.HIGH_RATE
JOURNAL = "ab" * 32


def receipt(i):
    sent = i * 1_000_000 // 220
    height = 2 + i // 110
    return dict(Index=i, Fee=8 << (i % 3), Height=height, Status="admitted",
                SentUS=sent, AckUS=sent+100, IncludedUS=(height-1)*500_000, ConfirmedUS=height*500_000)


class Throughput(unittest.TestCase):
    def test_full_window_and_drain(self):
        rows = [receipt(i) for i in range(396_000)]
        result = check.performance(rows, 1800, 1_980_000_000, HIGH)
        self.assertTrue(result["sustained_200_tps"])
        self.assertEqual(result["profile"], "sustained")
        self.assertNotIn("sustained_100_tps", result)
        self.assertEqual((result["target_tps"], result["lanes"]), (200, 2048))
        self.assertEqual((result["offered_tps"], result["confirmed_tps_with_drain"]), (220, 200))
        self.assertEqual((result["peak_rpc_overlap"], result["peak_unconfirmed"]), (1, 220))
        self.assertEqual(result["slowest_minute"]["confirmed"], 12_980)
        self.assertEqual(len(result["windows"]), 30)
        self.assertEqual(sum(row["Fee"] for row in rows), 7_392_000)
        with self.assertRaisesRegex(ValueError, "drain"):
            check.windows(rows, 1800, 1_980_000_001, HIGH)
        for change in (dict(Status="unknown"), dict(SentUS=1_800_000_000)):
            with patch.dict(rows[-1], change), self.assertRaisesRegex(ValueError, "late offer"):
                check.windows(rows, 1800, 1_980_000_000, HIGH)
        with self.assertRaisesRegex(ValueError, "incomplete workload"):
            check.windows(rows[:-1], 1800, 1_980_000_000, HIGH)
        # Delay twelve batches across a minute boundary near the end.
        # Both fixed minutes pass, but a rolling minute loses 1,320.
        for row in rows[1734*220:1740*220]:
            row["ConfirmedUS"] = 1_741_000_000
        self.assertEqual(check.slowest_minute(rows, 1800)["confirmed"], 11_880)
        with self.assertRaisesRegex(ValueError, "rolling minute"):
            check.performance(rows, 1800, 1_802_000_000, HIGH)

    def test_pilot_and_worker_limit(self):
        rows = [receipt(i) for i in range(66_000)]
        pilot = check.performance(rows, 300, 330_000_000, HIGH)
        self.assertEqual((pilot["window_seconds"], pilot["profile"]), (300, "pilot"))
        self.assertFalse(pilot["sustained_200_tps"])
        with self.assertRaisesRegex(ValueError, "drain"):
            check.windows(rows, 300, 330_000_001, HIGH)
        for row in rows[114*220:120*220]:
            row["ConfirmedUS"] = 121_000_000
        with self.assertRaisesRegex(ValueError, "rolling minute"):
            check.performance(rows, 300, 330_000_000, HIGH)
        smoke = rows[:6600]
        for row in smoke[:33]:
            row["AckUS"] = smoke[33]["SentUS"]
        with self.assertRaisesRegex(ValueError, "worker limit"):
            check.performance(smoke, 30, 31_000_000, HIGH)
        smoke[0]["AckUS"] = smoke[32]["SentUS"]
        self.assertEqual(check.performance(smoke, 30, 31_000_000, HIGH)["peak_rpc_overlap"], 32)
        for seconds, fees in ((30, 123_200), (300, 1_232_000), (1800, 7_392_000)):
            result = dict(fees=fees, credits=fees//2, burned=fees//2)
            check.check_charges(seconds, result, HIGH)
            for name in result:
                with patch.dict(result, {name: result[name] - 1}), self.assertRaisesRegex(ValueError, "charges"):
                    check.check_charges(seconds, result, HIGH)

    def test_confirmation_and_reply_cutoffs(self):
        seconds = 30
        rows = [receipt(i) for i in range(HIGH.rate * seconds)]
        confirmation = (seconds + 150) * check.MICROS
        joined = (seconds + 180) * check.MICROS
        last = [r for r in rows if r["Height"] == rows[-1]["Height"]]
        for row in last:
            row["ConfirmedUS"] = confirmation
        rows[-1]["AckUS"] = joined
        result = check.performance(rows, seconds, joined, HIGH)
        self.assertEqual(result["profile"], "smoke")
        self.assertFalse(result["sustained_200_tps"])
        with self.assertRaisesRegex(ValueError, "wrong duration"):
            check.performance(rows, seconds, joined+1, HIGH)
        with self.assertRaisesRegex(ValueError, "invalid schedule"):
            check.performance(rows, seconds, joined-1, HIGH)
        for row in last:
            row["ConfirmedUS"] += 1
        with self.assertRaisesRegex(ValueError, "confirmation deadline"):
            check.performance(rows, seconds, joined, HIGH)

    def test_worker_lifetime(self):
        # Confirmations arrive immediately. All 33 calls still overlap if
        # no worker gets its response before the last send.
        rows = [dict(SentUS=t, ConfirmedUS=t+1, AckUS=100) for t in reversed(range(33))]
        for workload in (check.STANDARD, HIGH):
            with self.subTest(workload=workload), patch.object(check, "timings", side_effect=lambda *_: {}), \
                    patch.object(check, "windows", return_value=[]), \
                    patch.object(check, "slowest_minute", return_value=dict(confirmed=workload.target * 60)):
                with self.assertRaisesRegex(ValueError, "worker limit"):
                    check.performance(rows, 1800, 1_802_000_000, workload)
                # The ACK at t=32 releases the worker for the send at t=32.
                with patch.dict(rows[-1], AckUS=32):
                    result = check.performance(rows, 1800, 1_802_000_000, workload)
                self.assertEqual(result["peak_unconfirmed"], 1)
                if workload == HIGH:
                    self.assertEqual(result["peak_rpc_overlap"], 32)
                else:
                    self.assertNotIn("peak_rpc_overlap", result)

    def test_block_capacity(self):
        for workload in (check.STANDARD, HIGH):
            for seconds in (30, 300, 1800):
                count = workload.rate * seconds
                blocks = (count + 127) // 128
                result = dict(peak_block=128, height=blocks+1, confirmed=count)
                check.check_capacity(result)
                for change in (dict(peak_block=129), dict(peak_block=0), dict(height=blocks)):
                    with self.subTest(workload=workload, seconds=seconds, change=change), \
                            self.assertRaisesRegex(ValueError, "block capacity"):
                        check.check_capacity(dict(result, **change))

    def test_stage_markers_at_both_rates(self):
        rows = [dict(SentUS=1, AckUS=2, ConfirmedUS=3)]
        for workload in (check.STANDARD, HIGH):
            for seconds in (30, 300, 1800):
                with self.subTest(workload=workload, seconds=seconds), \
                        patch.object(check, "timings", return_value={}), \
                        patch.object(check, "windows", return_value=[]), \
                        patch.object(check, "slowest_minute", return_value=dict(confirmed=workload.target * 60)):
                    result = check.performance(rows, seconds, (seconds+1)*check.MICROS, workload)
                    expected = {30: "smoke", 300: "pilot" if workload == HIGH else "sustained", 1800: "sustained"}
                    self.assertEqual(result["profile"], expected[seconds])
                    self.assertIs(result[f"sustained_{workload.target}_tps"], expected[seconds] == "sustained")
                    self.assertEqual("peak_rpc_overlap" in result, workload == HIGH)

    def test_profile_and_preflight(self):
        for target, seconds in ((True, 1800), (200.0, 1800), (200, 7200), (220, 1800), (200, 30.0)):
            with self.assertRaises(ValueError):
                check.select_workload(target, seconds)
        with tempfile.TemporaryDirectory() as temp:
            evidence = Path(temp) / "smoke"
            args = ["bench", "--sustain", "--target-tps", "200", "--node", "node", "--load", "load",
                    "--seconds", "30", "--evidence", str(evidence)]
            with patch("sys.argv", args), patch.object(driver.os, "umask"), \
                    patch.object(driver.shutil, "disk_usage") as disk, \
                    patch.object(driver, "run", side_effect=RuntimeError("stopped")) as run:
                disk.return_value.free = 6 << 30
                with self.assertRaisesRegex(RuntimeError, "stopped"):
                    driver.main()
            cfg = run.call_args.args[0]
            self.assertEqual((cfg.rate, cfg.seconds, cfg.target_tps), (220, 30, 200))
            self.assertEqual(json.loads((evidence / "run-status.json").read_text()), {"outcome": "incomplete"})
            cfg.rate = 110
            with patch.object(driver, "docker") as docker, self.assertRaisesRegex(RuntimeError, "rate"):
                driver.run(cfg, evidence)
            docker.assert_not_called()
            with patch("sys.argv", ["verify", "--target-tps", "200", "--seconds", "30", str(evidence)]), \
                    patch("sys.stderr", io.StringIO()), self.assertRaises(SystemExit):
                check.main()


class Evidence(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name)
        self.manifest, validators = pinned_manifest(2048)
        self.pin = sha256(self.manifest).hexdigest()
        (self.path / "manifest.bin").write_bytes(self.manifest)
        self.write("run-status.json", dict(outcome="incomplete"))
        self.ready = dict(kind="ready", time=0, elapsed=0, duration=30, rate=220, policy="fifo",
                          manifest_sha256=self.pin, heights=[3]*5, node_sha256="1"*64, load_sha256="2"*64,
                          nodes=NAMES, validators=validators, free_bytes=6 << 30, available_bytes=2 << 30,
                          compact_validators=False, cold_restart=False, **PROFILE)

    def write(self, file, value):
        (self.path / file).write_text(json.dumps(value) + "\n")

    def test_oversized_evidence_before_replay(self):
        # Simulate file metadata only. Do not allocate a large archive.
        for seconds in (30, 300, 1800):
            for name, maximum in (("blocks.jsonl", 12 << 30),
                                  ("transactions.jsonl", 1024 * HIGH.rate * seconds)):
                def stat(path):
                    return SimpleNamespace(st_size=maximum+1 if path.name == name else 1)

                with self.subTest(seconds=seconds, name=name), patch.object(Path, "is_file", return_value=True), \
                        patch.object(Path, "stat", stat), patch.object(Path, "read_bytes") as read, \
                        self.assertRaisesRegex(ValueError, f"invalid size for {name}"):
                    check.pinned_files(self.path, self.pin, seconds, HIGH)
                read.assert_not_called()

    def test_pilot_and_acceptance_timelines(self):
        for seconds, disk, memory, reserve_disk, reserve_memory in (
                (300, 16, 2, 3, 512), (1800, 40, 4, 5, 1024)):
            budget = HIGH.budget(seconds)
            self.assertEqual(budget, check.Budget(disk << 30, reserve_disk << 30, memory << 30,
                                                  reserve_memory << 20, 900, 1800, 1800))
            ready = dict(self.ready, duration=seconds, compact_validators=True, cold_restart=True,
                         free_bytes=budget.start_free, available_bytes=budget.start_memory)
            load = dict(kind="load", time=2, elapsed=2, seconds=seconds, rate=HIGH.rate, policy="fifo", **PROFILE)
            active = [stats(t) for t in range(3, seconds+3, 10)]
            end = load["elapsed"] + seconds
            finished = dict(kind="finished", elapsed=end+3, observed_seconds=seconds+3, heights=[end+5]*5)
            events = [ready, stats(1, "before"), load, *active, stats(end+2, "after"), finished,
                      dict(kind="shutdown", elapsed=end+4, nodes=NAMES)]
            events.extend(dict(kind="replica", elapsed=end+5+i) for i in range(5))
            cold = dict(kind="cold_start", elapsed=end+100, nodes=NAMES)
            events.extend([cold, dict(kind="cold_stopped", elapsed=end+200, nodes=NAMES)])
            events.extend(dict(kind="cold_replica", elapsed=end+201+i) for i in range(5))
            limits = dict(kind="limits", elapsed=end+206, min_free_bytes=budget.reserve_free,
                          min_available_bytes=budget.reserve_memory)
            events.append(limits)

            def verify():
                return check.check_observations(events, (seconds+1)*check.MICROS, self.pin, 2, seconds,
                                                validators=set(self.ready["validators"]), workload=HIGH)

            result = verify()
            self.assertEqual(result["samples"], seconds // 10)
            self.assertEqual(len(result["guest_io"]["windows"]), seconds // 300)
            # A single gap of exactly 45 seconds is allowed. Move the next
            # samples as well to keep all observations strictly ordered.
            for i in range(1, 6):
                active[i]["elapsed"] = 47 + i
            self.assertEqual(verify(), result)
            for item, field, bad, error in (
                    (active[1], "elapsed", 48.000001, "sampling gap"),
                    (active[-1], "elapsed", end, "resource samples"),
                    (ready, "free_bytes", budget.start_free-1, "reserve"),
                    (ready, "available_bytes", budget.start_memory-1, "reserve"),
                    (ready, "validators", ["wrong"]*4, "validator set"),
                    (limits, "min_free_bytes", budget.reserve_free-1, "reserve"),
                    (limits, "min_available_bytes", budget.reserve_memory-1, "reserve"),
                    (active[-1], "free_bytes", budget.reserve_free-1, "node sample"),
                    (active[-1], "available_bytes", budget.reserve_memory-1, "node sample"),
                    (active[-1]["io"], "device", "vdb", "guest I/O"),
                    (active[-1]["io"], "written_sectors", 0, "guest I/O"),
                    (active[-1]["io"], "full_us", 10**12, "guest I/O"),
                    (load, "rate", check.STANDARD.rate, "profile"),
                    (cold, "nodes", NAMES[::-1], "cold restart group"),
                    (finished, "observed_seconds", seconds-10, "host interval")):
                with self.subTest(seconds=seconds, field=field), patch.dict(item, {field: bad}), \
                        self.assertRaisesRegex(ValueError, error):
                    verify()

    def test_combined_interruption(self):
        for height in (False, True):
            with self.subTest(height=height), patch.dict(self.ready):
                self.combined_interruption(height)

    def combined_interruption(self, height):
        # The observer startup request alone never proves a successful trim.
        storage = dict(resident_index=True, packed_journal=True, trim_observer_wal=True)
        if height:
            storage["height_journal"] = True
        self.ready.update(duration=300, cold_restart=True, compact_validators=True, **storage)
        self.write("events.jsonl", self.ready)
        bench = dict(rate=220, seconds=300, elapsed_us=5000, resident_index=True, **PROFILE)
        self.write("benchmark.json", bench)
        (self.path / "transactions.jsonl").touch()
        args = ["inspect", "--seconds", "300", "--target-tps", "200", "--manifest-pin", self.pin,
                "--resident-index", "--packed-journal", "--trim-observer-wal", str(self.path)]
        if height:
            args.append("--height-journal")
        prior = dict(outcome="incomplete", accepted=False, signed_replay=False, sent=1, confirmed=0)
        with patch("sys.argv", args), patch("sys.stdout", io.StringIO()) as output, \
                patch.object(interrupted, "summarize", return_value=prior):
            interrupted.main()
        result = json.loads(output.getvalue())
        self.assertTrue(result["trim_observer_wal_requested"] and result["packed_journal"])
        self.assertEqual("height_journal" in result, height)
        self.assertIs(result.get("height_journal", False), height)
        self.assertNotIn("trim_observer_wal", result)
        self.assertFalse(result["accepted"] or result["signed_replay"])
        self.assertEqual(result["unconfirmed_sends"], 1)
        for field in storage:
            with patch.dict(storage, {field: False}), self.assertRaises(ValueError):
                interrupted.read_metadata(self.path, self.pin, 300, target_tps=200, **storage)
        for field in ("trim_observer_wal", "packed_journal", "height_journal"):
            self.write("benchmark.json", dict(bench, **{field: True}))
            with self.assertRaises(ValueError):
                interrupted.read_metadata(self.path, self.pin, 300, target_tps=200, **storage)

    def test_ordered_history_requires_all_replicas(self):
        report = dict(height=4200, app_hash="e"*64, journal_chain=JOURNAL)
        bench = dict(rate=220, seconds=300, elapsed_us=301_000_000, **PROFILE)
        checkpoint = "durable=4205 verified=4200 root=" + report["app_hash"]
        events = [dict(kind=kind, **PROFILE) for kind in ("ready", "load")]
        events.extend(dict(kind=kind, node=i, result=checkpoint, journal_chain=JOURNAL, **PROFILE)
                      for kind in ("replica", "cold_replica") for i in range(5))

        def verify():
            check.check_index_profile(events, bench, False, True, report, HIGH)

        verify()
        for item in (report, *events[2:]):
            with patch.dict(item), self.assertRaisesRegex(ValueError, "journal chain"):
                del item["journal_chain"]
                verify()
            for bad in (None, 1, JOURNAL.upper(), JOURNAL[:-1], JOURNAL + "0", "g"*64, "f"*64):
                with self.subTest(kind=item.get("kind"), node=item.get("node"), bad=bad), \
                        patch.dict(item, journal_chain=bad), self.assertRaisesRegex(ValueError, "journal chain"):
                    verify()
        for item in (bench, *events[:2]):
            with patch.dict(item, journal_chain=JOURNAL), self.assertRaisesRegex(ValueError, "journal chain"):
                verify()
        with patch.dict(events[-1], result=checkpoint + " journal=" + JOURNAL), self.assertRaises(ValueError):
            verify()
        # Identical malformed values across the report and every post-restart
        # observation cannot establish a canonical digest.
        for item in (report, *events[2:]):
            item["journal_chain"] = JOURNAL.upper()
        with self.assertRaisesRegex(ValueError, "report journal chain"):
            verify()

    def test_legacy_profile_rejects_ordered_evidence(self):
        report = dict(height=42, app_hash="e"*64)
        bench = dict(rate=110, seconds=300, elapsed_us=301_000_000)
        checkpoint = "durable=45 verified=42 root=" + report["app_hash"]
        events = [dict(kind=kind) for kind in ("ready", "load")]
        events.extend(dict(kind=kind, node=i, result=checkpoint)
                      for kind in ("replica", "cold_replica") for i in range(5))
        check.check_index_profile(events, bench, False, True, report)
        for record in (report, bench, *events):
            for value in (None, JOURNAL):
                with patch.dict(record, journal_chain=value), self.assertRaisesRegex(ValueError, "journal chain"):
                    check.check_index_profile(events, bench, False, True, report)
        with patch.dict(events[2], result=checkpoint + " journal=" + JOURNAL), self.assertRaises(ValueError):
            check.check_index_profile(events, bench, False, True, report)
        for name in ("summary.json", "resources.json"):
            self.write(name, dict(journal_chain=JOURNAL))
            with self.assertRaisesRegex(ValueError, "journal chain"):
                check.check_index_publication(self.path, False)
            self.write(name, {})

    def test_combined_profile_publication(self):
        for height in (False, True):
            with self.subTest(height=height), patch.dict(self.ready):
                self.combined_profile_publication(height)

    def combined_profile_publication(self, height):
        storage = dict(resident_index=True, packed_journal=True, trim_observer_wal=True)
        if height:
            storage["height_journal"] = True
        profile = dict(**storage, **PROFILE)
        self.ready.update(duration=1800, cold_restart=True, compact_validators=True, **storage)
        bench = dict(rate=220, seconds=1800, elapsed_us=1_805_000_000, resident_index=True, **PROFILE)
        limits = dict(min_free_bytes=6 << 30, min_available_bytes=1 << 30)
        result = dict(height=4200, app_hash="e"*64, observations=limits, window_seconds=1800,
                      sustained_200_tps=True, journal_chain=JOURNAL, **profile)
        samples = [stats(1, "before"), stats(1808, "after")]
        events = [self.ready, samples[0], dict(kind="load", **profile), samples[1]]
        events.extend(dict(kind=kind, node=i, result="durable=4205 verified=4200 root=" + result["app_hash"],
                           journal_chain=JOURNAL, **profile) for kind in ("replica", "cold_replica") for i in range(5))
        report = dict(height=result["height"], app_hash=result["app_hash"], journal_chain=JOURNAL)
        check.check_index_profile(events, bench, cold=True, report=report, workload=HIGH, **storage)
        for field in profile:
            with patch.dict(events[-1], {field: False}), self.assertRaises(ValueError):
                check.check_index_profile(events, bench, cold=True, report=report, workload=HIGH, **storage)
        (self.path / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
        self.write("run-status.json", dict(outcome="passed"))
        self.write("summary.json", result)
        resources = dict(rate=220, seconds=1800, policy="fifo", manifest_sha256=self.pin,
                         height=result["height"], app_hash=result["app_hash"], resources=driver.summarize(samples),
                         **limits, **profile)
        self.write("resources.json", resources)
        args = ["verify", "--seconds", "1800", "--target-tps", "200", "--manifest-pin", self.pin,
                "--compact-validators", "--cold-restart", "--resident-index", "--packed-journal",
                "--trim-observer-wal", str(self.path)]
        if height:
            args.append("--height-journal")
        with patch("sys.argv", args), patch("sys.stdout", io.StringIO()), \
                patch.object(check, "check", return_value=result) as verify:
            check.main()
        verify.assert_called_once_with(self.path, 1800, True, True, manifest_pin=self.pin,
                                       target_tps=200, include_diagnostics=False, **dict(storage, height_journal=height))
        for field in profile:
            self.write("resources.json", dict(resources, **{field: False}))
            with self.assertRaisesRegex(ValueError, "resource report"):
                check.check_publication(self.path, self.pin, result, 1800, HIGH)

    def test_interrupted_lane(self):
        self.write("events.jsonl", self.ready)
        options = dict(seconds=30, target_tps=200)
        with self.assertRaisesRegex(ValueError, "counts are unknown"):
            interrupted.inspect(self.path, self.pin, **options)
        self.write("benchmark.json", dict(rate=220, seconds=30, elapsed_us=9_310_000, **PROFILE))
        with (self.path / "transactions.jsonl").open("w") as stream:
            for i in range(6600):
                sent = i * 1_000_000 // 220
                row = dict(Index=i, Hash="", Fee=0, SentUS=0, AckUS=0, Status="unsent",
                           Height=0, IncludedUS=0, ConfirmedUS=0)
                if i < 2048:
                    row.update(Hash=f"{i:064x}", Fee=8 << (i % 3), SentUS=sent, AckUS=sent+100, Status="unknown")
                print(json.dumps(row), file=stream)
        result = interrupted.inspect(self.path, self.pin, **options)
        self.assertFalse(result["accepted"] or result["signed_replay"])
        self.assertEqual(result["unconfirmed_sends"], 2048)
        self.assertEqual(result["by_ack"]["unknown"], dict(sent=2048, included=0, confirmed=0))
        first = result["first_unsent"]
        self.assertEqual((first["index"], first["lane"], first["due_us"]), (2048, 0, 9_309_090))
        for bad in (dict(target_tps=100), dict(resident_index=True), dict(seconds=1800)):
            with self.assertRaises(ValueError):
                interrupted.inspect(self.path, self.pin, **dict(options, **bad))
        self.write("run-status.json", dict(outcome="passed"))
        with self.assertRaisesRegex(ValueError, "incomplete"):
            interrupted.inspect(self.path, self.pin, **options)

    def test_smoke_ledger_and_publication(self):
        # Exercise the Python accounting oracle with synthetic witnesses.
        # The separate Go verifier checks real signatures in a live run.
        path = self.path
        owners = [self.manifest[44+i*1992+1960:44+(i+1)*1992] for i in range(4)]
        genesis = int.from_bytes(self.manifest[36:44], "little")
        stamp = datetime.fromtimestamp(genesis, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        net = sha256(b"QBTC/QNR2/network\0" + self.manifest).digest()
        chain = "qnr2-" + base64.urlsafe_b64encode(net).decode().rstrip("=")
        points = [sha256(b"QBTC/QNR2/grant\0" + net + i.to_bytes(4, "little")).digest() for i in range(2048)]
        amounts = [10**20 // 2048] * 2048
        balances = [10**20, 0, 0, 0]
        with (path / "blocks.jsonl").open("w") as blocks, (path / "transactions.jsonl").open("w") as receipts:
            for h in range(1, 62):
                txs = []
                for i in range(max(0, h-2)*110, (h-1)*110):
                    row = receipt(i)
                    step, lane = divmod(i, 2048)
                    dst = (lane % 3 + step + 1) % 4
                    balances[(dst-1) % 4 if step else 0] -= amounts[lane]
                    amounts[lane] -= row["Fee"]
                    balances[dst] += amounts[lane]
                    body = (b"QNR2\x02\0" + net + b"\x01\0" + points[lane] + bytes(4) + b"\x01\0" +
                            amounts[lane].to_bytes(16, "little") + b"\x01" + owners[dst])
                    points[lane] = sha256(b"QBTC/QNR2/tx\0" + body).digest()
                    raw = body + bytes(5261)
                    txs.append(base64.b64encode(raw).decode())
                    print(json.dumps(dict(row, Hash=sha256(raw).hexdigest())), file=receipts)
                votes = [] if h == 1 else [dict(block_id_flag=2)] * 4
                header = dict(height=str(h), chain_id=chain, time=stamp)
                block = dict(header=header, data=dict(txs=txs), last_commit=dict(signatures=votes))
                print(json.dumps(dict(Block=block)), file=blocks)
        root = "a" * 64
        self.write("report.json", dict(chain=chain, height=61, transfers=6600, claims=0, redeemed=["0"]*4,
                   balances=list(map(str, balances)), subsidies=["0"]*4, fees=["15400"]*4,
                   issued=[str(10**20)] + ["0"]*5, gross=str(10**20), live=str(10**20 - 123_200),
                   burned="61600", unclaimed="61600", app_hash=root, results_hash="b"*64, successor="c"*64,
                   journal_chain=JOURNAL))
        header = dict(height="62", chain_id=chain, app_hash=root, last_results_hash="b"*64)
        for i in range(5):
            self.write(f"node{i}.json", dict(Block=dict(header=header, data=dict(txs=None)),
                       Commit=dict(height="62", block_id=dict(hash="c"*64))))
        (path / "started").write_text("1970-01-01T00:00:01.9Z")
        (path / "collected").touch()
        bench = dict(rate=220, seconds=30, elapsed_us=31_500_000, **PROFILE)
        self.write("benchmark.json", bench)
        load = dict(kind="load", time=2, elapsed=2, seconds=30, rate=220, policy="fifo", **PROFILE)
        samples = [stats(1, "before"), stats(3), stats(13), stats(23), stats(34, "after")]
        events = [self.ready, samples[0], load, *samples[1:],
                  dict(kind="finished", elapsed=35, observed_seconds=33, heights=[62]*5),
                  dict(kind="shutdown", elapsed=36, nodes=NAMES)]
        events.extend(dict(kind="replica", elapsed=37+i, node=i, result=f"durable=62 verified=61 root={root}",
                           journal_chain=JOURNAL, **PROFILE) for i in range(5))
        events.append(dict(kind="limits", elapsed=42, min_free_bytes=6 << 30, min_available_bytes=1 << 30))
        (path / "events.jsonl").write_text("".join(json.dumps(e)+"\n" for e in events))
        options = dict(manifest_pin=self.pin, target_tps=200)
        result = check.check(path, 30, **options)
        self.assertFalse(result["sustained_200_tps"])
        self.assertEqual(result["journal_chain"], JOURNAL)
        report = json.loads((path / "report.json").read_text())
        for replacement in ({}, dict(journal_chain=JOURNAL.upper()), dict(journal_chain=None)):
            partial = {k: v for k, v in report.items() if k != "journal_chain"}
            self.write("report.json", dict(partial, **replacement))
            with self.assertRaisesRegex(ValueError, "report journal chain"):
                check.pinned_files(path, self.pin, 30, HIGH)
        self.write("report.json", report)
        self.assertEqual((result["fees"], result["confirmed"], result["peak_block"]), (123_200, 6600, 110))
        self.assertEqual(result["observations"]["guest_io"]["windows"][0]["end"], 30)
        for bad in (dict(target_tps=100), dict(resident_index=True), dict(manifest_pin=None),
                    dict(manifest_pin="d"*64), dict(compact=True, cold=True)):
            with self.assertRaises(ValueError):
                check.check(path, 30, **dict(options, **bad))
        for record in [bench, self.ready, load, *events[-6:-1]]:
            for bad in (dict(lanes=1024), dict(target_tps=200.0), dict(resident_index=True)):
                with patch.dict(record, bad), self.assertRaises(ValueError):
                    check.check_index_profile(events, bench, False, False, result, HIGH)
        for tip in (61, 63):
            finished = next(e for e in events if e["kind"] == "finished")
            with patch.dict(finished, heights=[62]*4 + [tip]), self.assertRaisesRegex(ValueError, "final height"):
                check.check_index_profile(events, bench, False, False, result, HIGH)
        self.write("summary.json", result)
        resources = dict(rate=220, seconds=30, policy="fifo", manifest_sha256=self.pin, height=61,
                         app_hash=root, resources=driver.summarize(samples), min_free_bytes=6 << 30,
                         min_available_bytes=1 << 30, **PROFILE)
        self.write("resources.json", resources)
        args = ["verify", "--target-tps", "200", "--seconds", "30", "--manifest-pin", self.pin, str(path)]
        with patch("sys.argv", args), patch("sys.stdout", io.StringIO()) as output:
            with self.assertRaisesRegex(ValueError, "incomplete"):
                check.main()
            self.write("run-status.json", dict(outcome="passed"))
            check.main()
            self.assertEqual(json.loads(output.getvalue()), result)
        for replacement in ({}, dict(journal_chain=JOURNAL.upper()), dict(journal_chain="f"*64)):
            summary = {k: v for k, v in result.items() if k != "journal_chain"}
            self.write("summary.json", dict(summary, **replacement))
            with self.assertRaisesRegex(ValueError, "run summary"):
                check.check_publication(path, self.pin, result, 30, HIGH)
        self.write("summary.json", result)
        self.write("resources.json", dict(resources, lanes=1024))
        with self.assertRaisesRegex(ValueError, "resource report"):
            check.check_publication(path, self.pin, result, 30, HIGH)
        self.write("summary.json", dict(result, sustained_200_tps=0))
        with self.assertRaisesRegex(ValueError, "run summary"):
            check.check_publication(path, self.pin, result, 30, HIGH)


if __name__ == "__main__":
    unittest.main()
