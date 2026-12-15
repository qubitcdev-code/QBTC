#!/usr/bin/env python3
"""Regression cases for the independent QNR2 workload checker."""
import copy
import unittest

from check_qnr2_live import GRANT, Ledger, WITNESS, check_elapsed, interruptions, summary


class Acceptance(unittest.TestCase):
    def setUp(self):
        self.events = [{"duration": 1800}, {"time": 0},
                       {"node": 0, "time": 240, "heights": [20] * 5},
                       {"node": 0, "time": 267, "heights": [0, 26, 26, 26, 26]},
                       {"node": 0, "time": 270, "heights": [27] * 5}]
        self.votes = {h: [2, 2, 1 if h <= 26 else 2, 2] for h in range(21, 30)}
        self.receipts = {22, 24}

    def check(self):
        return interruptions(self.events, [2, 1, 3, 0], self.votes, [240], self.receipts)

    def test_monotonic_duration(self):
        self.assertEqual(check_elapsed(0, 1, {"elapsed": 1802, "time": 1801}, 1800), -2)
        for elapsed, wall in [(1799.99, 1801), (1800, 1799), (1805, 1801)]:
            with self.assertRaises(ValueError):
                check_elapsed(0, 1, {"elapsed": elapsed, "time": wall}, 1800)

    def test_restart_clock_skew(self):
        self.events[2]["time"] = 239
        self.check()
        self.events[2]["time"] = 236
        with self.assertRaises(ValueError):
            self.check()

    def test_absence(self):
        outage, = self.check()
        self.assertEqual(outage["resumed_height"], 27)
        self.assertEqual(outage["offline_transactions"], 2)
        self.events[3]["time"] = 242
        with self.assertRaises(ValueError):
            self.check()

    def test_no_new_votes(self):
        for flags in self.votes.values():
            flags[2] = 1
        with self.assertRaises(ValueError):
            self.check()

    def test_wrong_slot(self):
        for flags in self.votes.values():
            flags[2] = 2
        with self.assertRaises(ValueError):
            self.check()

    def test_no_outage_transactions(self):
        self.receipts = {27}
        with self.assertRaises(ValueError):
            self.check()

    def test_stale_replica(self):
        self.events[4]["heights"][0] = 23
        with self.assertRaises(ValueError):
            self.check()

    def test_claim_at_signing_height(self):
        # Only the independent arithmetic is under test here. The Go
        # verifier requires real signatures on the same bodies.
        owner = bytes(32)
        slot = bytes(1952) + (1).to_bytes(8, "little") + owner
        grant = bytes(1) + GRANT.to_bytes(16, "little") + owner + (1).to_bytes(8, "little")
        ledger = Ledger(b"QNR2" + bytes(40) + slot * 4 + (1).to_bytes(4, "little") + grant)
        ledger.subsidies[0] = 150
        for amount in (99, 101, 150, 100):
            raw = (b"QRC2" + ledger.network + bytes(17) +
                   amount.to_bytes(16, "little") + bytes(WITNESS))
            trial = copy.deepcopy(ledger)
            if amount != 100:
                with self.assertRaises(ValueError):
                    trial.transaction(raw, 5, claim_target=100)
            else:
                self.assertEqual(trial.transaction(raw, 5, claim_target=100), 0)
                self.assertEqual(trial.balances[0], GRANT + 99)
                self.assertEqual(trial.burned, 1)

    def test_observed_nearest_rank(self):
        stats = summary(range(100))
        self.assertEqual([stats[k] for k in ("p50", "p95", "p99", "max")], [49, 94, 98, 99])


if __name__ == "__main__":
    unittest.main()
