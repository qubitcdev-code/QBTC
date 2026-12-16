"""Exercise wallet report checks and container boundaries without Docker."""
from argparse import Namespace
from contextlib import redirect_stdout
from hashlib import sha256
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import qnr2_wallet as wallet


def report():
    return dict(height=6, checkpoint_height=8, index=0, grant_atoms="100000000000000000000",
                fee_atoms="1", slot0_atoms="99999999999999999991", slot1_atoms="8",
                app_hash="a"*64, results_hash="b"*64, tx_hash="c"*64, successor="d"*64, body_id="e"*64)


ROOT = "a"*64
ROW = f"durable=12 verified=6 root={ROOT}"


class WalletReport(unittest.TestCase):
    def test_checkpoint(self):
        base = report()
        wallet.check_report(base, [ROW]*5)
        for key, value in (("height", 7), ("height", 0), ("checkpoint_height", 5), ("index", 1),
                           ("grant_atoms", "100"), ("fee_atoms", 1), ("slot1_atoms", "9"),
                           ("app_hash", "A"*64), ("results_hash", "b"*63)):
            with self.subTest(key=key, value=value), self.assertRaises(RuntimeError):
                wallet.check_report({**base, key: value}, [ROW]*5)
        for final in ("", ROW.replace("12", "6"), ROW.replace("6 ", "7 "), ROW.replace(ROOT, "c"*64)):
            with self.subTest(final=final), self.assertRaises(RuntimeError):
                wallet.check_report(base, [ROW]*4 + [final])
        with self.assertRaises(RuntimeError):
            wallet.check_report(base, [ROW]*4)

    def simulate(self, fault=None):
        with tempfile.TemporaryDirectory() as temp, redirect_stdout(io.StringIO()):
            work = Path(temp).resolve()
            for name in ("node", "load", "wallet", "probe"):
                (work / name).touch()
            out = work / "out"
            out.mkdir()
            args = Namespace(node=work / "node", load=work / "load", wallet=work / "wallet",
                             probe=work / "probe", evidence=out)
            phases, removed = [], []
            pin = sha256(b"manifest").hexdigest()

            def docker(*parts, **kwargs):
                self.assertNotIn("-p", parts)
                if parts[:2] == ("network", "create"):
                    self.assertIn("--internal", parts)
                    return "bridge"
                if parts[:2] == ("network", "rm"):
                    removed.append(parts[-1])
                if "init" in parts:
                    self.assertIn("--compact-validators", parts)
                    source = work / "homes" / "coordinator"
                    source.mkdir(parents=True)
                    (source / "manifest.bin").write_bytes(b"manifest")
                    (source / "slot0.seed").write_bytes(b"test")
                if "status" in parts:
                    return "[3,3,3,3,3]"
                if parts[0] == "wait":
                    if parts[1].endswith("-invalid"):
                        return "1"
                    return "\n".join(["0"]*(len(parts)-1))
                if "/wallet" in parts:
                    self.assertIn(f"{work}/public:/public:ro", parts)
                    self.assertIn(f"{work}/client:/state", parts)
                    self.assertFalse(any("/signing:" in str(p) or "/homes/" in str(p) for p in parts))
                    if "--network=none" not in parts:
                        self.assertIn(pin, parts)
                        self.assertEqual("--init" in parts, not phases)
                        folder = work / "client" / "db"
                        folder.mkdir(exist_ok=True)
                        (folder / "checkpoint.db").write_bytes(b"state")
                if "/probe" in parts:
                    phase = next(p.split("=")[1] for p in parts if p.startswith("QBTC_WALLET_PHASE="))
                    phases.append(phase)
                    self.assertIn(f"QBTC_WALLET_PIN={pin}", parts)
                    self.assertEqual(f"{work}/signing:/keys:ro" in parts, phase == "first")
                    self.assertEqual("--network=none" in parts, phase == "offline")
                    if phase == "first":
                        (out / "report.json").write_text(json.dumps(report()))
                    if fault == "changed" and phase == "check":
                        (out / "manifest.bin").write_bytes(b"other")
                    if fault == "skip" and phase == "reopen":
                        return "--- SKIP: TestWalletDocker "
                    return "--- PASS: TestWalletDocker (1s)"
                if "replica" in parts:
                    self.assertIn(f"{out}:/out:ro", parts)
                    self.assertIn("--network=none", parts)
                    return ROW
                return ""

            with patch.object(wallet, "docker", side_effect=docker):
                if fault:
                    with self.assertRaisesRegex(RuntimeError, "skipped" if fault == "skip" else "manifest"):
                        wallet.run(args, work)
                else:
                    wallet.run(args, work)
                    self.assertEqual(phases, ["first", "reopen", "check", "offline"])
            self.assertEqual(removed, ["bridge"])
            self.assertEqual((out / "summary.json").exists(), not fault)

    def test_isolation_and_recovery(self):
        for fault in (None, "skip", "changed"):
            with self.subTest(fault=fault):
                self.simulate(fault)


if __name__ == "__main__":
    unittest.main()
