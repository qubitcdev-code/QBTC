"""Independently verify the checked-in ASCII QBTC devnet genesis vector."""

from base64 import urlsafe_b64encode
from hashlib import sha256
import json
from pathlib import Path
from struct import pack


def strict_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"Duplicate fixture property: {key}")
        result[key] = value
    return result


def unsupported_number(number):
    raise ValueError(f"Unsupported fixture number: {number}")


def load(path):
    return json.loads(
        path.read_text(encoding="ascii"),
        object_pairs_hook=strict_object,
        parse_float=unsupported_number,
        parse_constant=unsupported_number,
    )


def require_equal(label, actual, expected):
    if actual != expected:
        raise SystemExit(f"Genesis vector mismatch: {label}")


def verify(version, stem, width, scale):
    root = Path(__file__).resolve().parents[1]
    directory = root / "genesis" / "testdata"
    manifest = load(directory / f"{stem}.json")
    vector = load(directory / f"{stem}-vector.json")
    # This known fixture uses only ASCII strings, integers, and containers.
    # In this subset sorted compact JSON uses the required JCS bytes.
    canonical = json.dumps(
        manifest, ensure_ascii=False, sort_keys=True, separators=(",", ":")
    ).encode("ascii")
    require_equal("canonical bytes", canonical, (directory / f"{stem}.jcs.json").read_bytes())

    network = sha256(f"QBTC/NETWORK/v{version}\0".encode("ascii") + canonical).digest()
    txid = sha256(f"QBTC/GENESIS/v{version}\0".encode("ascii") + network).digest()
    chain_id = "qbtc-" + urlsafe_b64encode(network).decode("ascii").rstrip("=")
    validators = [bytes.fromhex(item["public_key"]) for item in manifest["validators"]]
    require_equal("validator count", len(validators), 4)
    require_equal("validator key sizes", [len(key) for key in validators], [1952] * 4)
    require_equal("validator order", validators, sorted(set(validators)))
    require_equal("validator powers", [item["power"] for item in manifest["validators"]], [1] * 4)
    addresses = [sha256(key).digest()[:20].hex() for key in validators]

    alice = bytes.fromhex(load(root / "testdata" / f"transfer-v{version}.json")["alice_public_key"])
    alice_owner = sha256(b"QBTC/OWNER/v1\0" + alice).hexdigest()
    require_equal("Alice allocation", manifest["allocations"], [
        {"amount": str(100 * scale), "condition_type": 1, "owner_id": alice_owner}
    ])
    records = [
        txid + pack("<I", index) + int(item["amount"]).to_bytes(width, "little")
        + bytes([item["condition_type"]])
        + bytes.fromhex(item["owner_id"])
        for index, item in enumerate(manifest["allocations"])
    ]
    app_hash = sha256(
        f"QBTC/STATE/v{version}\0".encode("ascii") + network + bytes(8 + width)
        + pack("<Q", len(records)) + b"".join(records)
    ).hexdigest()

    for field, value in {
        "network_id": network.hex(),
        "chain_id": chain_id,
        "genesis_tx_id": txid.hex(),
        "validator_addresses": addresses,
        "initial_records": [record.hex() for record in records],
        "initial_app_hash": app_hash,
    }.items():
        require_equal(field, value, vector[field])
    print(f"QBTC wire v{version} genesis vector verified")


if __name__ == "__main__":
    verify(1, "devnet-v0.1", 8, 10**8)
    verify(2, "devnet-v2", 16, 10**18)
