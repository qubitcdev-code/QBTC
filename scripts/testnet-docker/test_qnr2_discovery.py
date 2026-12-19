import unittest

from qnr2_discovery import follow_anchor, plan, qbtc, verify_pages


class DiscoveryTest(unittest.TestCase):
    def test_signed_plan_and_fee_precision(self):
        manifest = bytes(44) + b"".join(bytes(1960) + bytes([i])*32 for i in range(4))
        receipts = [{"Index": i, "Height": 9 + i // 10} for i in range(50)]
        for height, counts, fees in [(3, [50, 0, 0, 0], 0), (9, [40, 4, 3, 3], 176),
                                     (13, [0, 17, 17, 16], 920)]:
            result = plan(manifest, receipts, height)
            self.assertEqual(list(map(len, result.values())), counts)
            self.assertEqual(sum(n for coins in result.values() for _, n, _ in coins), 100 * 10**18 - fees)
            self.assertEqual(len({p for coins in result.values() for p, _, _ in coins}), 50)
        self.assertEqual(qbtc(1), "0.000000000000000001")
        self.assertEqual(qbtc(10**20), "100")
        self.assertEqual(qbtc(0), "0")
        with self.assertRaises(RuntimeError):
            plan(manifest, receipts[:-1]+receipts[:1], 13)

    def test_changed_page_fails(self):
        anchor = dict(chain_id="chain", height=4, app_hash="root", results_hash="results", sha256="snapshot")
        coins = [(f"{i:064x}:0", 1, 3) for i in range(17)]
        owner = "ba" * 32

        def fetch(req, **edits):
            start = 16 if req.get("cursor") == "ab"*40 else 0
            page = dict(chain="chain", height="4", app_hash="root", results_hash="results",
                        historical=True, snapshot_sha256="snapshot", owner=owner, offset=start,
                        total_outputs=17, total_atoms="17", total_qbtc=qbtc(17),
                        coins=[dict(point=p, owner=owner, atoms="1", qbtc=qbtc(1), first_height="3", present=True)
                               for p, _, _ in coins[start:start+16]])
            if not start:
                page["next_cursor"] = "ab"*40
            else:
                page.update(edits)
            return page

        self.assertEqual(verify_pages(fetch, anchor, owner, coins), dict(outputs=17, pages=2, atoms="17"))
        for edit in (dict(coins=[]), dict(owner="other"), dict(snapshot_sha256="other"),
                     dict(offset=0), dict(total_atoms="18"), dict(height="5"), dict(historical=False),
                     dict(next_cursor="ab"*40)):
            with self.subTest(edit=edit), self.assertRaises(RuntimeError):
                verify_pages(lambda req: fetch(req, **edit), anchor, owner, coins)

    def test_live_pages_share_one_checkpoint(self):
        base = dict(chain_id="lab", sha256="ab"*32, height=5)
        owner = "cd"*32
        first = dict(chain="lab", height="15", successor="10"*32, base_height="5",
                     historical=False, base_snapshot_sha256=base["sha256"], app_hash="11"*32,
                     results_hash="12"*32, signed_at="2026-12-13T00:01:00.123456789Z",
                     expires_at="2026-12-13T00:02:00.123456789Z", owner=owner, coins=[],
                     total_outputs=0, total_atoms="0", total_qbtc="0", offset=0)
        anchor = follow_anchor(first, base, 14)

        def fetch(req):
            self.assertEqual(req, dict(method="discover_live", owner=owner, min_height="15",
                                       at_successor=first["successor"]))
            return first

        self.assertEqual(verify_pages(fetch, anchor, owner, [], live=True), dict(outputs=0, pages=1, atoms="0"))
        offline = dict(anchor, sha256="ff"*32)
        historical = dict(first, historical=True, snapshot_sha256=offline["sha256"])
        self.assertEqual(verify_pages(lambda req: historical, offline, owner, []), dict(outputs=0, pages=1, atoms="0"))
        for field in ("successor", "signed_at"):
            with self.subTest(field=field), self.assertRaises(RuntimeError):
                verify_pages(lambda req: dict(historical, **{field: "wrong"}), offline, owner, [])
        for edit in (dict(historical=True), dict(height="13"), dict(base_height="6"),
                     dict(base_snapshot_sha256="ed"*32), dict(expires_at="2026-12-13T00:02:01Z")):
            with self.subTest(edit=edit), self.assertRaises(RuntimeError):
                follow_anchor(dict(first, **edit), base, 14)
        for edit in (dict(historical=True), dict(height="16"), dict(base_height="6"),
                     dict(snapshot_sha256="wrong"), dict(successor="11"*32), dict(signed_at="other"),
                     dict(base_snapshot_sha256="ef"*32), dict(expires_at="other")):
            with self.subTest(edit=edit), self.assertRaises(RuntimeError):
                verify_pages(lambda req: dict(first, **edit), anchor, owner, [], live=True)


if __name__ == "__main__":
    unittest.main()
