"""Exercise the unattended run gates without waiting for Docker."""
import base64
from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch

import qnr2_soak as soak


class Soak(unittest.TestCase):
    def test_profiles(self):
        soak.check_duration(soak.DAY, 86406, 86400500)
        soak.check_duration(soak.SMOKE, 95, 91000)
        for host, driver in [(93, 90000), (86410, 86399999), (86400, 86401000), (90000, 86400000)]:
            with self.assertRaises(RuntimeError):
                soak.check_duration(soak.DAY, host, driver)
        with self.assertRaises(RuntimeError):
            soak.schedule(3600)

    @patch.object(soak, "docker")
    def test_graceful_stop(self, docker):
        docker.side_effect = ["", "0\n0", "", "0\n137", "", "0"]
        soak.stop_cleanly("a", "b")
        for _ in range(2):
            with self.assertRaisesRegex(RuntimeError, "unclean node"):
                soak.stop_cleanly("a", "b")

    def test_reserve(self):
        for left, right, minimum in ((2, 12, 3), (12, 2, 3), (11, 15, 12), (3, 4, 4)):
            with self.assertRaises(RuntimeError):
                soak.check_free(soak.GIB * left, soak.GIB * right, minimum)
        soak.check_free(3 * soak.GIB, 4 * soak.GIB)

    @patch.object(soak.Guard, "space", return_value={})
    def test_progress(self, space):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            guard = soak.Guard(directory, "")
            guard.tick(0, "running")
            path = directory / "blocks.jsonl"
            path.write_bytes(b"block")
            guard.tick(200, "offline")
            beat = json.loads((directory / "heartbeat.json").read_text())
            self.assertEqual((beat["status"], beat[path.name]), ("offline", 5))
            with self.assertRaisesRegex(RuntimeError, "stalled transactions"):
                guard.tick(241, "running")
            path.write_bytes(b"")
            with self.assertRaisesRegex(RuntimeError, "truncated blocks"):
                guard.tick(242, "running")

    def test_outages(self):
        slots = [1, 3, 2, 0]
        votes = {h: [2] * 4 for h in range(1, 42)}
        heights, events = set(), []
        for i, cut in enumerate([3600, 25200, 46800, 68400]):
            base = 10*i+1
            votes[base+2][slots[i]] = 1
            heights.add(base+2)
            offline, stopped = [base+1] * 5, [base+5] * 5
            offline[i] = stopped[i] = 0
            events.extend([dict(kind="stop", elapsed=cut, node=i, heights=[base]*5),
                           dict(kind="offline", elapsed=cut+1, node=i, heights=offline),
                           dict(kind="start", elapsed=cut+91, node=i, heights=stopped),
                           dict(kind="recovered", elapsed=cut+100, node=i, heights=[base+6]*5)])

        def verify():
            return soak.check_restarts(events, slots, votes, heights, soak.DAY)

        self.assertEqual([r["offline_transactions"] for r in verify()], [1]*4)
        heights.remove(3)
        with self.assertRaisesRegex(RuntimeError, "no confirmed transaction"):
            verify()
        # A pre-shutdown omission and an inclusion without a successor
        # at restart cannot substitute for a confirmed offline transaction.
        for h in (2, 6):
            heights.add(h)
            votes[h][slots[0]] = 1
            with self.assertRaisesRegex(RuntimeError, "no confirmed transaction"):
                verify()
            heights.remove(h)
        heights.add(3)
        for h in range(7, 12):
            votes[h][slots[0]] = 1
        with self.assertRaisesRegex(RuntimeError, "absence or return"):
            verify()
        events[2]["elapsed"] -= 1
        with self.assertRaisesRegex(RuntimeError, "invalid downtime"):
            verify()
        events.pop()
        with self.assertRaisesRegex(RuntimeError, "missing restart"):
            verify()

    @patch.object(soak.time, "sleep")
    def test_height_retries(self, sleep):
        healthy, partial = [8]*5, [8, 0, 8, 8, 8]
        self.assertEqual(soak.healthy_heights(Mock(side_effect=[partial, healthy])), healthy)
        self.assertEqual(soak.healthy_heights(Mock(return_value=partial), 1), partial)
        failed = Mock(return_value=partial)
        with self.assertRaisesRegex(RuntimeError, "unhealthy"):
            soak.healthy_heights(failed)
        self.assertEqual(failed.call_count, 3)

    @patch.object(soak, "privileged")
    def test_retained_logs(self, privileged):
        paths = [f"/containers/{i}/{i}-json.log" for i in range(5)]
        privileged.return_value = [v for p in paths for v in (p, "10")] + [paths[1]+".1", "32"]
        self.assertEqual(soak.retained_logs(paths), [10, 42, 10, 10, 10])
        privileged.return_value = privileged.return_value[2:]
        with self.assertRaisesRegex(RuntimeError, "missing Docker logs"):
            soak.retained_logs(paths)

    def test_rotation_and_invalid_sample(self):
        metrics = dict(work_free=4*soak.GIB, docker_free=4*soak.GIB, home_bytes=8,
                       evidence_bytes=16, rss_kib=[4096]*5, heights=[8]*5,
                       usage=[f"qnr-{i} 2% 4MiB / 4GiB" for i in range(5)])
        rows = [dict(metrics, retained_log_bytes=[n]*5) for n in (41, 63, 36)]
        logs = soak.soak_resources(rows)[0]["retained_log_bytes"]
        self.assertEqual(logs, dict(first=41, last=36, growth=-5, peak=63))
        rows[-1]["heights"] = [0]*5
        with self.assertRaisesRegex(RuntimeError, "incomplete resource"):
            soak.soak_resources(rows)

    def test_smoke_no_offline_tx(self):
        events = [dict(node=0, kind=kind, elapsed=t, heights=heights) for kind, t, heights in (
            ("stop", 25, [7]*5), ("offline", 26, [0]+[7]*4),
            ("start", 38, [0]+[8]*4), ("recovered", 42, [9]*5))]
        result = soak.check_restarts(events, [0, 1, 2, 3], {8: [1,2,2,2], 9: [2]*4}, set(), soak.SMOKE)
        self.assertEqual(result[0]["offline_transactions"], 0)

    def test_cadence(self):
        rows = [dict(SentMS=i*30000, InclusionMS=5000, ConfirmationMS=10000) for i in range(2880)]
        soak.check_receipts(rows, soak.DAY, 86400000)
        rows[1]["SentMS"] = 29998
        with self.assertRaisesRegex(RuntimeError, "day cadence"):
            soak.check_receipts(rows, soak.DAY, 86400000)
        rows[1]["SentMS"] = 30000
        with self.assertRaisesRegex(RuntimeError, "incomplete traffic"):
            soak.check_receipts(rows[:-10], soak.DAY, 86400000)
        rows[0]["ConfirmationMS"] = 35000
        with self.assertRaisesRegex(RuntimeError, "overlapping"):
            soak.check_receipts(rows, soak.DAY, 86400000)

    def test_signing_checkpoint(self):
        # The claim is delayed by two empty blocks after signing.
        blocks, receipts = [], []
        for h in range(1, 13):
            txs = []
            if h in (2, 4, 6, 8, 12):
                raw = bytes([h])
                txs.append(base64.b64encode(raw).decode())
                receipts.append(dict(Hash=sha256(raw).hexdigest(), Height=h,
                                     Kind="claim" if h == 12 else "transfer",
                                     SignedAfter=9 if h == 12 else h-1,
                                     SentMS=h*5000, InclusionMS=12, ConfirmationMS=14))
            block = dict(header=dict(height=h, chain_id="test", time=h), data=dict(txs=txs),
                         last_commit=dict(signatures=[] if h == 1 else [dict(block_id_flag=2)]*4))
            blocks.append(dict(Block=block))
        ledger = Mock(chain="test", claims=0, fees=[0]*4)
        ledger.advance.side_effect = lambda h, *_: setattr(ledger, "subsidies", [h]*4)
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)

            def replay():
                for name, rows in (("blocks", blocks), ("transactions", receipts)):
                    (directory / (name+".jsonl")).write_text("\n".join(map(json.dumps, rows))+"\n")
                soak.replay(directory, ledger, {"height": 12}, soak.SMOKE, 90000)

            replay()
            ledger.transaction.assert_called_with(bytes([12]), 5, 9)
            receipts[-1]["SignedAfter"] = 11
            with self.assertRaisesRegex(RuntimeError, "receipt mismatch"):
                replay()
            receipts.pop()
            with self.assertRaisesRegex(RuntimeError, "missing receipt"):
                replay()


if __name__ == "__main__":
    unittest.main()
