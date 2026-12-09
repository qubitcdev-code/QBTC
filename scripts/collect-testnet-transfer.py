#!/usr/bin/env python3
"""Compare authenticated transfer receipts and print public rehearsal evidence."""

import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import time
from urllib.parse import urlsplit


MAX_HEIGHT = (1 << 63) - 1
MAX_MONEY = {1: MAX_HEIGHT, 2: 92_233_720_368_547_758_070_000_000_000}
ANCHOR_FIELDS = ("chain_id", "execution_height", "block_hash", "app_hash", "results_hash", "burned_fees")
TRANSFER_FIELDS = ANCHOR_FIELDS + ("transaction_id", "transaction_hash", "transaction_count")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def hash_text(value):
    require(isinstance(value, str) and re.fullmatch("[0-9a-f]{64}", value),
            "expected a lowercase 32-byte identifier")
    return value


def atomic_units(value, bound):
    require(isinstance(value, str) and re.fullmatch("0|[1-9][0-9]{0,28}", value),
            "expected an atomic-unit amount in canonical decimal")
    amount = int(value)
    require(amount <= bound, "amount exceeds the monetary bound")
    return amount


def endpoint_identity(value):
    parsed = urlsplit(value)
    require(parsed.scheme in ("http", "https") and parsed.hostname and parsed.username is None
            and parsed.password is None and not (parsed.query or parsed.fragment),
            "RPC endpoints must use HTTP or HTTPS without credentials, query, or fragment")
    return parsed.scheme, parsed.hostname, parsed.port or (443 if parsed.scheme == "https" else 80), parsed.path.rstrip("/")


def node_json(binary, arguments, timeout):
    result = subprocess.run([str(binary), *arguments], check=False, capture_output=True, timeout=timeout)
    require(result.returncode == 0, f"qbtc-node {arguments[0]} exited with status {result.returncode}; "
            "run the node command directly for diagnostics")
    document = json.loads(result.stdout)
    require(isinstance(document, dict), f"qbtc-node {arguments[0]} did not return a JSON object")
    return document


def collect(args):
    require(endpoint_identity(args.reference_rpc) != endpoint_identity(args.observer_rpc),
            "provide distinct reference and observer RPC endpoints")
    submission = json.loads(args.receipt.read_bytes())
    transport = hash_text(submission["transaction_hash"])
    transaction = hash_text(submission["transaction_id"])
    sender, recipient = hash_text(args.sender), hash_text(args.recipient)
    require(sender != recipient, "sender and recipient owner IDs must differ")
    original_id, delimiter, raw_index = args.input.partition(":")
    require(delimiter and re.fullmatch("0|[1-9][0-9]{0,9}", raw_index), "expected --input TXID:INDEX")
    original = hash_text(original_id), int(raw_index)
    require(original[1] < 1 << 32, "input index exceeds the wire bound")
    manifest = args.manifest.read_bytes()
    protocol_version = json.loads(manifest)["protocol_version"]
    require(type(protocol_version) is int and protocol_version in MAX_MONEY, "unsupported manifest protocol version")
    bound = MAX_MONEY[protocol_version]
    amount, fee = atomic_units(args.amount, bound), atomic_units(args.fee, bound)
    require(amount > 0 and 2 <= args.height < MAX_HEIGHT, "amount must be positive and height must allow H-1 and H+1")
    version = node_json(args.node, ["version"], args.timeout)
    manifest_before = hashlib.sha256(manifest).hexdigest()
    elapsed = {}

    def verify(label, endpoint, height, owner=None, transfer=False):
        command = ["verify", "--manifest", str(args.manifest), "--rpc", endpoint, "--height", str(height)]
        if owner is not None:
            command += ["--owner-id", owner]
        if transfer:
            command += ["--tx-hash", transport]
        start = time.monotonic()
        receipt = node_json(args.node, command, args.timeout)
        elapsed[label] = round(time.monotonic() - start, 3)
        require(receipt["execution_height"] == height, "verification returned the wrong height")
        return receipt

    reference = verify("reference_transfer", args.reference_rpc, args.height, transfer=True)
    paid = verify("observer_recipient", args.observer_rpc, args.height, recipient, transfer=True)
    change = verify("observer_sender", args.observer_rpc, args.height, sender, transfer=True)
    before = verify("observer_funding", args.observer_rpc, args.height - 1, sender)
    for receipt in (paid, change):
        require(all(receipt[field] == reference[field] for field in TRANSFER_FIELDS),
                "authenticated reference and observer receipts disagree")
    require(reference["transaction_hash"] == transport and reference["transaction_id"] == transaction,
            "verified transaction does not match the submission receipt")
    require(reference["transaction_count"] == 1, "isolate the rehearsal transfer in a one-transaction block")
    require(before["chain_id"] == paid["chain_id"], "funding proof belongs to a different network")
    require(atomic_units(paid["burned_fees"], bound) - atomic_units(before["burned_fees"], bound) == fee,
            "verified fee delta does not match the expected fee")

    def outpoint(output):
        return output["tx_id"], output["index"]

    funding = [output for output in before["unspent_outputs"] if outpoint(output) == original]
    require(len(funding) == 1 and funding[0]["owner_id"] == sender and funding[0]["condition_type"] == 1,
            "funding output was not present under the expected sender at H-1")
    require(all(outpoint(output) != original for output in change["unspent_outputs"]),
            "funding output remains unspent after the transfer")

    def transfer_outputs(receipt, owner, expected):
        found = [output for output in receipt["unspent_outputs"] if output["tx_id"] == transaction]
        require([output["index"] for output in found] == list(expected),
                "verified transfer outputs do not match the expected indexes")
        for output in found:
            require(output["owner_id"] == owner and output["condition_type"] == 1
                    and atomic_units(output["amount"], bound) == expected[output["index"]],
                    "verified transfer output does not match the expected owner or amount")
        return found

    change_amount = atomic_units(funding[0]["amount"], bound) - amount - fee
    require(change_amount >= 0, "transfer amount and fee exceed the authenticated funding")
    outputs = transfer_outputs(paid, recipient, {0: amount})
    outputs += transfer_outputs(change, sender, {1: change_amount} if change_amount else {})
    require(hashlib.sha256(args.manifest.read_bytes()).hexdigest() == manifest_before,
            "manifest bytes changed during verification")
    return {
        "candidate": version,
        "manifest_file_sha256": manifest_before,
        "funding_anchor": {field: before[field] for field in ANCHOR_FIELDS},
        "transfer_anchor": {field: reference[field] for field in TRANSFER_FIELDS},
        "spent_input": funding[0],
        "outputs": outputs,
        "burned_fee": str(fee),
        "verification_elapsed_seconds": elapsed,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--node", required=True, type=lambda value: Path(value).resolve())
    parser.add_argument("--manifest", required=True, type=Path)
    parser.add_argument("--reference-rpc", required=True)
    parser.add_argument("--observer-rpc", required=True)
    parser.add_argument("--receipt", required=True, type=Path)
    parser.add_argument("--height", required=True, type=int)
    parser.add_argument("--input", required=True)
    parser.add_argument("--sender", required=True)
    parser.add_argument("--recipient", required=True)
    parser.add_argument("--amount", required=True)
    parser.add_argument("--fee", required=True)
    parser.add_argument("--timeout", type=int, default=120, help="seconds allowed per node invocation")
    args = parser.parse_args()
    try:
        require(args.timeout > 0, "timeout must be positive")
        report = collect(args)
    except (KeyError, OSError, TypeError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"Transfer evidence rejected: {error}", file=sys.stderr)
        return 1
    print(json.dumps(report, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
