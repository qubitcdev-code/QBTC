"""Offline checks for the disposable Docker rehearsal."""

from contextlib import ExitStack
import json
import subprocess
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

        resources = {}
        image, network, first, second = "sha256:" + "a"*64, "b"*64, "c"*64, "d"*64

        def docker(*args, **kwargs):
            calls.append(args)
            if "--label" in args:
                label, owner = args[args.index("--label") + 1].split("=")
                self.assertEqual(label, assets.OWNER_LABEL)
                labels = {label: owner}
                if args[0] == "build":
                    resources[image] = dict(Id=image, RepoTags=[self.lab.name + ":latest"], Config=dict(Labels=labels))
                    return b"built"
                if args[:2] == ("network", "create"):
                    resources[network] = dict(Id=network, Name=self.lab.name, Labels=labels, Internal=True)
                    return network.encode()
                name = args[args.index("--name") + 1]
                cid = first
                if name.endswith("-1"):
                    if not signal:
                        raise RuntimeError("create failed")
                    assets.request_stop(15, None)
                    cid = second
                resources[cid] = dict(Id=cid, Name="/" + name, Config=dict(Labels=labels))
                return cid.encode()
            if args[:3] == ("image", "inspect", "--format"):
                return image.encode()
            if args[1] == "inspect":
                return json.dumps([resources[args[2]]]).encode()
            if args[1] == "ls":
                return b""
            self.assertIn("rm", args)
            return b""

        with patch.object(assets, "docker", docker), patch.object(assets, "run", cli):
            with self.assertRaises(SystemExit if signal else RuntimeError):
                self.lab.execute()
        expected = [("rm", "-f", first), ("network", "rm", network), ("image", "rm", image)]
        if signal:
            expected.insert(0, ("rm", "-f", second))
        self.assertEqual([args for args in calls if "rm" in args], expected)
        labels = [args[args.index("--label") + 1] for args in calls if "--label" in args]
        self.assertEqual(len(set(labels)), 4)

    def test_timeout_after_creation(self):
        for kind in ("image", "network", "container"):
            with self.subTest(kind=kind), ExitStack() as stack:
                rid = ("sha256:" if kind == "image" else "") + "f"*64
                item = dict(Id=rid, Name="/lab" if kind == "container" else "lab", RepoTags=["lab:latest"])
                labels = {assets.OWNER_LABEL: "owner"}
                item.update(dict(Labels=labels) if kind == "network" else dict(Config=dict(Labels=labels)))
                cli = stack.enter_context(patch.object(assets, "docker", side_effect=[
                    subprocess.TimeoutExpired("docker", 60), b"", rid.encode(), json.dumps([item]).encode(), b""]))
                stack.enter_context(patch.object(assets.time, "sleep"))
                stack.enter_context(patch.object(assets.secrets, "token_hex", return_value="owner"))
                with self.assertRaises(subprocess.TimeoutExpired):
                    assets.create_owned(stack, kind, "lab")
                calls = [call.args for call in cli.call_args_list]
                self.assertIn(assets.OWNER_LABEL + "=owner", calls[0])
                for lookup in calls[1:3]:
                    self.assertEqual(lookup[:2], (kind, "ls"))
                    self.assertIn("label=" + assets.OWNER_LABEL + "=owner", lookup)
                    self.assertIn("--no-trunc", lookup)
                self.assertEqual(calls[3], (kind, "inspect", rid))
                self.assertEqual(calls[4], ("rm", "-f", rid) if kind == "container" else (kind, "rm", rid))

    def test_cleanup_rechecks_owner_and_tags(self):
        rid = "sha256:" + "a"*64
        item = dict(Id=rid, RepoTags=["lab:latest"], Config=dict(Labels={assets.OWNER_LABEL: "owner"}))
        for reason, change in [("foreign", dict(Config=dict(Labels={}))),
                               ("unexpected image tags", dict(RepoTags=["lab:latest", "other:latest"]))]:
            with self.subTest(reason=reason), patch.object(assets.secrets, "token_hex", return_value="owner"), \
                    patch.object(assets, "docker", side_effect=[b"", rid.encode(), json.dumps([item]).encode(),
                                                              json.dumps([item | change]).encode()]) as cli:
                with self.assertRaisesRegex(ValueError, reason), ExitStack() as stack:
                    self.assertEqual(assets.create_owned(stack, "image", "lab"), rid)
                self.assertFalse(any("rm" in call.args for call in cli.call_args_list))

    def test_uncertain_creation_fails_closed(self):
        rid = "a"*64
        for reason, replies in [
            ("cannot confirm", [b""] * 6),
            ("ambiguous", [(rid + "\n" + "b"*64).encode()]),
            ("invalid Docker resource ID", [b"short"]),
            ("foreign", [rid.encode(), json.dumps([dict(Id=rid, Name="lab", Labels={})]).encode()]),
            ("foreign", [rid.encode(), json.dumps([dict(Id=rid, Name="lab",
                         Labels={assets.OWNER_LABEL: "other"})]).encode()]),
            ("ID mismatch", [rid.encode(), json.dumps([dict(Id="b"*64)]).encode()]),
            ("unexpected network name", [rid.encode(), json.dumps([dict(Id=rid, Name="other",
                                           Labels={assets.OWNER_LABEL: "owner"})]).encode()]),
        ]:
            with self.subTest(reason=reason), patch.object(assets.time, "sleep"), patch.object(
                    assets, "docker", side_effect=replies) as cli:
                with self.assertRaisesRegex((RuntimeError, ValueError), reason):
                    assets.recover_creation("network", "lab", "owner", True)
                self.assertFalse(any("rm" in call.args for call in cli.call_args_list))


if __name__ == "__main__":
    unittest.main()
