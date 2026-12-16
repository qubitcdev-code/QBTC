#!/usr/bin/env python3
"""Exercise compact storage accounting without a Docker daemon.

The simulated history models caller observations only. It intentionally
has no valid signatures. The real run must pass the Go verifier first.
"""

import base64
from datetime import datetime, timezone
from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest

from check_qnr2_live import GRANT, Ledger, WITNESS, rows
from qnr2_retention import CUTS, DOWNTIMES, SECONDS, reclaimed, validate_store, validate_tail, verify


def block_id(height):
    return f"{height:064x}"


def store(base, tip):
    sizes = dict.fromkeys(("qnr2.db", "blockstore.db", "state.db", "cs.wal"), 4096)
    if base == 1:
        sizes["tx_index.db"] = 4096
    return dict(base=base, tip=tip, hashes=[block_id(h) for h in range(base, tip+1)], bytes=sizes)


class RetentionChecks(unittest.TestCase):
    def test_sealed_prefix_across_rollover(self):
        before = {"wal.998": 11, "wal.999": 22, "wal.1000": 33}
        self.assertEqual(reclaimed(before, {"wal.1000": 33, "wal.1001": 44}), 33)
        self.assertEqual(reclaimed(before, {"wal.999": 22, "wal.1000": 33}), 11)

    def test_ambiguous_wal_inventory(self):
        before = {"wal.000": 11, "wal.001": 22, "wal.002": 33}
        for after in ({}, before, {"wal.000": 11}, {"wal.002": 34},
                      {"wal.000": 11, "wal.002": 33}, {"wal.002": 33, "wal.004": 1}):
            with self.subTest(after=after), self.assertRaises(RuntimeError):
                reclaimed(before, after)
        for name, size in (("wal.000", 0), ("wal.000", -1), ("wal.000", True),
                           ("wal.0000", 1), ("wal.0", 1), ("wal.000.bak", 1)):
            with self.subTest(name=name, size=size), self.assertRaises(RuntimeError):
                reclaimed({name: size, "wal.001": 22}, {"wal.001": 22})

    def test_changed_tail_of_same_length(self):
        stop = dict(before={"wal.000": 11, "wal.001": 22}, after={"wal.001": 22},
                    before_sha256={"wal.000": "0"*64, "wal.001": "1"*64},
                    after_sha256={"wal.001": "2"*64})
        with self.assertRaisesRegex(RuntimeError, "modified WAL tail"):
            validate_tail(stop)
        stop["after_sha256"].clear()
        with self.assertRaisesRegex(RuntimeError, "missing WAL digest"):
            validate_tail(stop)

    def test_block_boundaries(self):
        for tip in (80, 95, 96, 111):
            signed = [block_id(h) for h in range(1, tip+1)]
            base = tip // 16 * 16 - 63
            self.assertEqual(validate_store(store(base, tip), signed, False)["count"], 64 + tip % 16)
            self.assertEqual(validate_store(store(1, tip), signed, True)["count"], tip)

    def test_bad_store(self):
        signed = [block_id(h) for h in range(1, 101)]
        for base, tip, archive in ((1, 100, False), (32, 100, False), (17, 100, False),
                                   (49, 100, False), (33, 99, False), (33, 100, True)):
            with self.subTest(base=base, tip=tip), self.assertRaises(RuntimeError):
                validate_store(store(base, tip), signed, archive)
        for index in (0, -1):
            row = store(33, 100)
            row["hashes"][index] = "0"*64
            with self.assertRaisesRegex(RuntimeError, "hash mismatch"):
                validate_store(row, signed, False)
        row = store(33, 100)
        row["hashes"].pop()
        with self.assertRaisesRegex(RuntimeError, "retained heights"):
            validate_store(row, signed, False)
        row = store(33, 100)
        row["bytes"]["tx_index.db"] = 4096
        with self.assertRaises(RuntimeError):
            validate_store(row, signed, False)
        row = store(1, 100)
        del row["bytes"]["tx_index.db"]
        with self.assertRaisesRegex(RuntimeError, "incomplete observer archive"):
            validate_store(row, signed, True)
        for name in store(1, 100)["bytes"]:
            row = store(1, 100)
            row["bytes"][name] = 0
            with self.subTest(name=name), self.assertRaises(RuntimeError):
                validate_store(row, signed, True)


def operation(ledger, seq):
    if seq % 5 == 0:
        for offset in range(4):
            slot = (seq//5 - 1 + offset) % 4
            old = ledger.redeemed[slot]
            credit = ledger.subsidies[slot] + ledger.fees[slot]
            if credit > old + 1:
                raw = (b"QRC2" + ledger.network + bytes([slot]) + old.to_bytes(16, "little") +
                       credit.to_bytes(16, "little") + bytes(WITNESS))
                return raw, "claim", ledger.transaction(raw, seq, credit, slot)
        raise AssertionError("no claimable slot")
    value = ledger.value - 8 * (seq % 4 + 1)
    owner = ledger.owners[(ledger.transfers + 1) % 4]
    raw = (b"QNR2\x02\0" + ledger.network + b"\x01\0" + ledger.point + bytes(4) +
           b"\x01\0" + value.to_bytes(16, "little") + b"\x01" + owner + bytes(WITNESS))
    return raw, "transfer", ledger.transaction(raw, seq)


def write_rows(path, items):
    with path.open("w") as stream:
        for item in items:
            print(json.dumps(item), file=stream)


def rehearsal(directory):
    """Generate one block per second and a signed-successor interval per operation."""
    def utc(second):
        return datetime.fromtimestamp(second, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

    manifest = (b"QNR2" + bytes(40) +
                b"".join(bytes([i])*1952 + (1).to_bytes(8, "little") + bytes([i])*32 for i in range(4)) +
                (1).to_bytes(4, "little") + b"\0" + GRANT.to_bytes(16, "little") + bytes(32) +
                (1).to_bytes(8, "little"))
    ledger = Ledger(manifest)
    (directory / "manifest.bin").write_bytes(manifest)
    (directory / "started").write_text(utc(0))
    slots = [2, 0, 3, 1]
    tip = SECONDS + 2
    root = "c" * 64
    events = [dict(kind="ready", time=-1, validators=[ledger.keys[i] for i in slots], duration=SECONDS),
              dict(kind="load", time=0)]
    outages = []
    stops = []
    for i, (cut, duration) in enumerate(zip(CUTS, DOWNTIMES)):
        low, high = cut + 1, cut + 1 + duration
        outages.append((low, high, slots[i]))
        stopped = [low]*5
        stopped[i] = 0
        stops.append(dict(before={"wal.000": 100, "wal.001": 200},
                          before_sha256={"wal.000": "0"*64, "wal.001": "1"*64},
                          after_sha256={"wal.001": "1"*64}, downtime_seconds=duration,
                          after={"wal.001": 200}, offline=stopped))
        events.extend([dict(kind="stop", node=i, time=cut, heights=[cut]*5),
                       dict(kind="start", node=i, time=high, heights=[high if j != i else 0 for j in range(5)]),
                       dict(kind="recovered", node=i, time=high+1, heights=[high+1]*5)])
    for when in range(0, SECONDS+1, 20):
        if not any(low <= when <= high for low, high, _ in outages):
            events.append(dict(kind="stats", time=when, usage=[f"node-{i} 1% 2MiB" for i in range(5)],
                               log_bytes=[when]*5, rss_kib=[1024]*5, heights=[when+1]*5,
                               stores=[store(17, 17)["bytes"] for _ in range(4)]+[store(1, 1)["bytes"]]))
    events.append(dict(kind="finished", time=SECONDS+2, elapsed=SECONDS+2, heights=[tip]*5))
    for i in range(5):
        events.append(dict(kind="replica", node=i, time=SECONDS+3+i,
                           result=f"durable={tip} verified={SECONDS} root={root}"))
    write_rows(directory / "events.jsonl", sorted(events, key=lambda e: e["time"]))
    decisions, samples = [], []
    for h in range(1, SECONDS+1):
        flags = [2]*4 if h > 1 else []
        for low, high, slot in outages:
            if low < h-1 <= high:
                flags[slot] = 1
        txs, fee = [], 0
        if h % 2 == 0:
            raw, kind, fee = operation(ledger, h//2)
            txs.append(base64.b64encode(raw).decode())
            samples.append(dict(Height=h, Submitted=utc(h-2), InclusionMS=1000, ConfirmationMS=2000,
                                SentNS=(h-2)*10**9, ConfirmedNS=h*10**9,
                                Hash=sha256(raw).hexdigest(), Kind=kind))
        ledger.advance(utc(h-1), flags, fee)
        block = dict(header=dict(height=str(h), time=utc(h-1), chain_id=ledger.chain),
                     last_commit=dict(signatures=[dict(block_id_flag=f) for f in flags]), data=dict(txs=txs))
        decisions.append(dict(Block=block, Commit=dict(height=str(h), block_id=dict(hash=block_id(h).upper()))))
    write_rows(directory / "transactions.jsonl", samples)
    write_rows(directory / "blocks.jsonl", decisions)
    successor = dict(Commit=dict(height=str(SECONDS+1), block_id=dict(hash=block_id(SECONDS+1).upper())))
    for i in range(5):
        (directory / f"node{i}.json").write_text(json.dumps(successor))
    subsidy = sum(ledger.subsidies)
    report = dict(height=SECONDS, app_hash=root, results_hash="f"*64,
                  balances=list(map(str, ledger.balances)), subsidies=list(map(str, ledger.subsidies)),
                  fees=list(map(str, ledger.fees)), redeemed=list(map(str, ledger.redeemed)),
                  issued=list(map(str, [GRANT, 0, subsidy, 0, 0, 0])), gross=str(GRANT+subsidy),
                  burned=str(ledger.burned), live=str(sum(ledger.balances)),
                  unclaimed=str(subsidy + sum(ledger.fees) - sum(ledger.redeemed)),
                  transfers=ledger.transfers, claims=ledger.claims)
    (directory / "report.json").write_text(json.dumps(report))
    stores = [store(tip//16*16-63, tip) for _ in range(4)] + [store(1, tip)]
    (directory / "history.json").write_text(json.dumps(dict(stores=stores, stops=stops)))


class Observations(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)
        rehearsal(self.directory)

    def test_complete_rehearsal(self):
        result = verify(self.directory)
        self.assertEqual([r["slot"] for r in result["restarts"]], [2, 0, 3, 1])
        self.assertEqual([r["wal_reclaimed_bytes"] for r in result["restarts"]], [100]*4)
        self.assertEqual(result["stores"][4]["base"], 1)
        self.assertGreater(result["restarts"][3]["absent_decisions"], 79)

    def test_overlapping_tail(self):
        path = self.directory / "history.json"
        history = json.loads(path.read_text())
        for value, error in (("0"*64, "local block hash disagreement"), ("0", "invalid local block hash")):
            history["stores"][2]["hashes"][-1] = value
            path.write_text(json.dumps(history))
            with self.subTest(value=value), self.assertRaisesRegex(RuntimeError, error):
                verify(self.directory)

    def test_monotonic_deadline(self):
        path = self.directory / "transactions.jsonl"
        samples = list(rows(path))
        # Host wall time can lag a monotonic 900-second run by 180 ms.
        samples[-1]["Submitted"] = datetime.fromtimestamp(SECONDS-2.18, timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")
        write_rows(path, samples)
        verify(self.directory)
        # Even one nanosecond short fails, irrespective of wall time.
        samples[-1]["Submitted"] = datetime.fromtimestamp(SECONDS-2, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        samples[-1]["ConfirmedNS"] -= 1
        samples[-1]["ConfirmationMS"] -= 1
        write_rows(path, samples)
        with self.assertRaisesRegex(ValueError, "incomplete monotonic"):
            verify(self.directory)

    def test_receipt_clock(self):
        path = self.directory / "transactions.jsonl"
        samples = list(rows(path))
        for change in (dict(SentNS=None), dict(SentNS=True), dict(SentNS=1),
                       dict(ConfirmedNS=None), dict(ConfirmedNS=10**13)):
            altered = dict(samples[1], **change)
            write_rows(path, samples[:1] + [altered] + samples[2:])
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, "monotonic timing"):
                verify(self.directory)

    def test_missing_storage_sample(self):
        path = self.directory / "events.jsonl"
        events = list(rows(path))
        next(e for e in events if e["kind"] == "stats")["stores"].pop()
        write_rows(path, events)
        with self.assertRaisesRegex(RuntimeError, "missing disk samples"):
            verify(self.directory)

    def test_missing_middle_store(self):
        path = self.directory / "events.jsonl"
        events = list(rows(path))
        samples = [e["stores"] for e in events if e["kind"] == "stats"]
        del samples[len(samples)//2][2]["state.db"]
        write_rows(path, events)
        with self.assertRaisesRegex(RuntimeError, "incomplete disk sample"):
            verify(self.directory)

    def test_storage_growth_and_peak(self):
        path = self.directory / "events.jsonl"
        events = list(rows(path))
        samples = [e["stores"][2] for e in events if e["kind"] == "stats"]
        samples[0]["cs.wal"] = 8192
        samples[1]["cs.wal"] = 16384
        samples[-1]["qnr2.db"] = 12288
        write_rows(path, events)
        path = self.directory / "history.json"
        history = json.loads(path.read_text())
        history["stores"][2]["bytes"]["qnr2.db"] = 12288
        path.write_text(json.dumps(history))
        stores = verify(self.directory)["stores"]
        self.assertEqual(stores[2]["initial_bytes"], samples[0])
        self.assertEqual(stores[2]["growth_bytes"],
                         {"cs.wal": -4096, "qnr2.db": 8192, "blockstore.db": 0, "state.db": 0})
        # The WAL and ledger reach their respective maxima at different times.
        self.assertEqual(stores[2]["peak_sampled_bytes"], 16384 + 3 * 4096)
        self.assertEqual(stores[4]["peak_sampled_bytes"], 5 * 4096)

    def test_unconfirmed_outage(self):
        path = self.directory / "history.json"
        history = json.loads(path.read_text())
        history["stops"][0]["offline"] = [0] + [CUTS[0] + DOWNTIMES[0]]*4
        path.write_text(json.dumps(history))
        with self.assertRaisesRegex(RuntimeError, "confirmed transfer"):
            verify(self.directory)

    def test_short_final_outage(self):
        path = self.directory / "history.json"
        history = json.loads(path.read_text())
        low = CUTS[3] + 1 + DOWNTIMES[3] - 79
        history["stops"][3]["offline"] = [low, low, low, 0, low]
        path.write_text(json.dumps(history))
        with self.assertRaisesRegex(RuntimeError, "full block window"):
            verify(self.directory)

    def test_unfunded_slot_is_skipped(self):
        tx_path = self.directory / "transactions.jsonl"
        archive = self.directory / "blocks.jsonl"
        samples = list(rows(tx_path))
        decisions = list(rows(archive))
        # A long absence can leave the usual claimant without fresh credit.
        # The signed payload must select the next funded slot. Change the
        # slot and the receipt hash together so the oracle must catch it.
        for i, sample in enumerate(samples[4::5]):
            txs = decisions[sample["Height"] - 1]["Block"]["data"]["txs"]
            raw = bytearray(base64.b64decode(txs[0]))
            if raw[36] != i % 4:
                self.assertGreater(sample["Height"], CUTS[3])
                raw[36] = i % 4
                txs[0] = base64.b64encode(raw).decode()
                sample["Hash"] = sha256(raw).hexdigest()
                break
        else:
            self.fail("no fallback claim in the fixture")
        write_rows(tx_path, samples)
        write_rows(archive, decisions)
        with self.assertRaisesRegex(ValueError, "claim order"):
            verify(self.directory)

    def test_wrong_successor_hash(self):
        path = self.directory / "node4.json"
        item = json.loads(path.read_text())
        item["Commit"]["block_id"]["hash"] = block_id(SECONDS)
        path.write_text(json.dumps(item))
        with self.assertRaisesRegex(RuntimeError, "hash mismatch"):
            verify(self.directory)

    def test_durable_height_disagreement(self):
        path = self.directory / "events.jsonl"
        events = list(rows(path))
        events[-1]["result"] = events[-1]["result"].replace(f"durable={SECONDS+2}", f"durable={SECONDS+1}")
        write_rows(path, events)
        with self.assertRaisesRegex(RuntimeError, "store heights disagree"):
            verify(self.directory)


if __name__ == "__main__":
    unittest.main()
