"""Exercise the single-operator check without opening sockets or signing transactions."""

import argparse
import base64
import importlib.util
import json
from pathlib import Path
import unittest
from unittest.mock import patch


SCRIPT = Path(__file__).with_name("check-local-testnet.py")
SPEC = importlib.util.spec_from_file_location("check_local_testnet", SCRIPT)
health = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(health)


class LocalTestnetTests(unittest.TestCase):
    def setUp(self):
        self.urls = [f"http://127.0.0.1:{26657 + i}" for i in range(4)]
        self.args = argparse.Namespace(rpc=self.urls.copy(), timeout=1, bin="qbtc-node", manifest="manifest.json")
        self.chain = "qbtc-test"
        self.validators = [{"address": f"{i + 10:040X}", "power": "1"} for i in range(4)]
        self.status = [{
            "node_info": {"id": f"{i + 1:040x}", "network": self.chain},
            "validator_info": {"address": validator["address"], "voting_power": "1"},
            "sync_info": {"latest_block_height": "20", "catching_up": False},
        } for i, validator in enumerate(self.validators)]
        self.heights = [21] * 4
        self.snapshot_hashes = ["cd" * 32] * 4
        self.next_ids = [row["node_info"]["id"] for row in self.status]
        self.offline = None
        self.sampled = set()
        self.checked = []
        self.receipt = {
            "chain_id": self.chain, "execution_height": 20, "block_hash": "ab" * 32,
            "app_hash": "cd" * 32, "results_hash": "ef" * 32, "burned_fees": "1", "unspent_count": 1,
        }
        self.receipts = [self.receipt.copy() for _ in self.urls]

    def rpc(self, url, path, deadline):
        if url == self.offline:
            raise ConnectionRefusedError("offline")
        index = self.urls.index(url)
        if path.strip("/") == "status":
            status = self.status[index]
            if url in self.sampled:
                status["node_info"]["id"] = self.next_ids[index]
                status["sync_info"]["latest_block_height"] = str(self.heights[index])
            return status
        self.assertIn("abci_query", path)
        self.sampled.add(url)
        snapshot = {"execution_height": 20, "app_hash": self.snapshot_hashes[index], "burned_fees": "1",
                    "genesis_supply": "100", "network_id": "11" * 32,
                    "utxos": [{"tx_id": "22" * 32, "index": 0, "amount": "99",
                               "owner_id": "33" * 32, "condition_type": 1}]}
        value = base64.b64encode(json.dumps(snapshot).encode()).decode()
        return {"response": {"code": 0, "height": "20", "value": value}}

    def node(self, args, deadline, *command):
        if command[0] == "genesis":
            return {"chain_id": self.chain, "validators": self.validators}
        self.assertEqual(command[0], "verify-snapshot")
        url = command[command.index("--rpc") + 1]
        self.checked.append(url)
        receipt = self.receipts[self.urls.index(url)]
        if receipt is None:
            raise RuntimeError("invalid signed successor")
        return receipt

    def check(self):
        with patch.object(health, "rpc", self.rpc), patch.object(health, "node", self.node):
            return health.check(self.args)

    def test_healthy_checks_all_four_endpoints(self):
        self.assertEqual(self.check()["receipt"], self.receipt)
        self.assertCountEqual(self.checked, self.urls)

    def test_duplicate_endpoint(self):
        self.args.rpc[3] = self.urls[0]
        with self.assertRaises((ValueError, RuntimeError)):
            self.check()

    def test_duplicate_node_id(self):
        self.status[3]["node_info"]["id"] = self.status[0]["node_info"]["id"]
        with self.assertRaises((ValueError, RuntimeError)):
            self.check()

    def test_duplicate_validator(self):
        self.status[3]["validator_info"]["address"] = self.validators[0]["address"]
        with self.assertRaises((ValueError, RuntimeError)):
            self.check()

    def test_wrong_chain(self):
        self.status[3]["node_info"]["network"] = "other-chain"
        with self.assertRaises((ValueError, RuntimeError)):
            self.check()

    def test_one_stalled_endpoint_cannot_supply_successor(self):
        self.heights[3] = 20
        with self.assertRaises((ValueError, RuntimeError)):
            self.check()
        self.assertEqual(self.checked, [])

    def test_offline_endpoint_is_identified(self):
        self.offline = self.urls[3]
        with self.assertRaisesRegex(RuntimeError, "127[.]0[.]0[.]1:26660"):
            self.check()

    def test_same_height_snapshot_divergence(self):
        self.snapshot_hashes[3] = "de" * 32
        with self.assertRaisesRegex(ValueError, "snapshots differ"):
            self.check()
        self.assertEqual(self.checked, [])

    def test_snapshots_older_than_fastest_initial_tip(self):
        self.status[3]["sync_info"]["latest_block_height"] = "21"
        with self.assertRaisesRegex(RuntimeError, "deadline"):
            self.check()
        self.assertEqual(self.checked, [])

    def test_changed_identity_at_successor(self):
        self.next_ids[3] = "01" * 20
        with self.assertRaisesRegex(ValueError, "identity changed"):
            self.check()

    def test_disagreement_after_verification(self):
        self.receipts[3]["results_hash"] = "00" * 32
        with self.assertRaises((ValueError, RuntimeError)):
            self.check()
        self.assertIn(self.urls[3], self.checked)

    def test_invalid_proof(self):
        self.receipts[3] = None
        with self.assertRaises((ValueError, RuntimeError)):
            self.check()
        self.assertIn(self.urls[3], self.checked)


if __name__ == "__main__":
    unittest.main()
