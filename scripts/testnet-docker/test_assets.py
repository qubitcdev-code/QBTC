"""Offline checks for the disposable Docker rehearsal."""

import json
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import patch

import assets


class AssetTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        binary = self.root / "fake"
        binary.write_bytes(b"test")
        self.lab = assets.Rehearsal(binary, assets.subnet("172.28.158.0/24"), self.root, self.root)
        self.addCleanup(setattr, assets, "cancelled", False)

    def test_subnet(self):
        for cidr in ("127.0.0.0/24", "192.0.2.0/24", "10.0.0.0/16", "10.0.0.1/24", "172.32.0.0/24"):
            with self.assertRaises(ValueError):
                assets.subnet(cidr)

    def test_slow_index_does_not_change_confirmation(self):
        self.lab.chain = "test"
        self.lab.genesis = self.root / "genesis.json"
        self.lab.tip = lambda _: 3
        digest = "ab" * 32
        preview = dict(status="preview", chain_id="test", transport_hash=digest)
        done = threading.Event()

        def elapsed(start):
            if threading.current_thread() is threading.main_thread():
                return 5
            done.set()
            return 2

        def observer(*args):
            self.assertTrue(done.wait(2))
            return dict(height=4, hash=digest)

        responses = [json.dumps(preview), json.dumps(dict(preview, status="confirmed", height=4))]
        with patch.object(assets, "run", side_effect=responses), patch.object(assets, "rpc", observer), \
                patch.object(assets, "seconds", elapsed):
            self.lab.pay(0, 1000, 10)
        self.assertEqual(self.lab.payments[0]["observer_inclusion_s"], 5)
        self.assertEqual(self.lab.payments[0]["confirmation_s"], 2)

    def test_cleanup_on_signal(self):
        self.check_cleanup(True)

    def test_cleanup_on_error(self):
        self.check_cleanup(False)

    def check_cleanup(self, signal):
        calls = []

        def cli(args):
            if args[1] == "wallet-init":
                return b'{"owner_id":"owner"}'
            for i in range(5):
                home = self.lab.homes / f"node{i}"
                (home / "config").mkdir(parents=True)
                (home / "config/genesis.json").write_text("{}")
                (home / "qal1.json").write_text(json.dumps({"Validator": f"{i:02x}"}))
            return b"chain"

        def docker(*args, **kwargs):
            calls.append(args)
            if args[:2] == ("network", "create"):
                return b"new-bridge"
            if args[:2] == ("network", "inspect"):
                return b'[{"Internal":true}]'
            if args[0] == "create":
                if args[2].endswith("-1"):
                    if signal:
                        assets.request_stop(15, None)
                        return b"second"
                    raise RuntimeError("create failed")
                return b"first"
            return b""

        with patch.object(assets, "docker", docker), patch.object(assets, "run", cli):
            with self.assertRaises(SystemExit if signal else RuntimeError):
                self.lab.execute()
        expected = [("rm", "-f", "first"), ("network", "rm", "new-bridge"),
                    ("image", "rm", self.lab.name)]
        if signal:
            expected.insert(0, ("rm", "-f", "second"))
        self.assertEqual(calls[-len(expected):], expected)


if __name__ == "__main__":
    unittest.main()
