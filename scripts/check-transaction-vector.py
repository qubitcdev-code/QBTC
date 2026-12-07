"""Check the wire version 1 reference transfer with Python and optional OpenSSL."""

import argparse
from hashlib import sha256
import json
from pathlib import Path
from struct import pack
import subprocess
from tempfile import TemporaryDirectory


def digest(data):
    return sha256(data).digest()


def outpoint(txid, index):
    return txid + pack("<I", index)


def owner(public_key):
    return digest(b"QBTC/OWNER/v1\0" + public_key)


def output(coins, public_key):
    return pack("<QB", coins * 100_000_000, 1) + owner(public_key)


def state_hash(network, height, burned, records):
    return digest(
        b"QBTC/STATE/v1\0" + network + pack("<QQQ", height, burned, len(records))
        + b"".join(records)
    )


def der(tag, data):
    length = len(data)
    size = bytes([length]) if length < 128 else b"\x82" + pack(">H", length)
    return bytes([tag]) + size + data


def verify_signature(openssl, public_key, message, signature, context):
    # SubjectPublicKeyInfo for id-ml-dsa-65 (2.16.840.1.101.3.4.3.18).
    algorithm = der(0x30, bytes.fromhex("0609608648016503040312"))
    spki = der(0x30, algorithm + der(0x03, b"\0" + public_key))
    with TemporaryDirectory() as directory:
        root = Path(directory)
        (root / "public.der").write_bytes(spki)
        (root / "message").write_bytes(message)
        (root / "signature").write_bytes(signature)
        subprocess.run([
            openssl, "pkeyutl", "-verify", "-pubin", "-keyform", "DER",
            "-inkey", str(root / "public.der"), "-rawin", "-in", str(root / "message"),
            "-sigfile", str(root / "signature"), "-pkeyopt", "context-string:" + context,
        ], check=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--openssl", metavar="EXECUTABLE", help="OpenSSL 3.5 or later")
    args = parser.parse_args()
    path = Path(__file__).resolve().parents[1] / "testdata" / "transfer-v1.json"
    vector = json.loads(path.read_text(encoding="ascii"))

    def check(name, expected):
        if vector[name] != expected:
            raise SystemExit(f"vector mismatch: {name}")

    network = bytes([0x11, 0x22]) + bytes(30)
    alice, bob, signature = (
        bytes.fromhex(vector[key]) for key in ("alice_public_key", "bob_public_key", "signature")
    )
    if len(alice) != 1952 or len(bob) != 1952 or len(signature) != 3309:
        raise SystemExit("incorrect ML-DSA-65 key or signature length")
    genesis = digest(b"QBTC/GENESIS/v1\0" + network)
    previous = output(100, alice)
    outputs = [output(10, bob), output(89, alice)]
    body = (
        pack("<H", 1) + network + pack("<H", 1) + outpoint(genesis, 0)
        + pack("<H", len(outputs)) + b"".join(outputs)
    )
    message = b"QBTC/SPEND/v1\0" + body + pack("<I", 0) + previous
    context = "QBTC/TX/v1"
    raw = body + alice + signature
    if len(body) != 156 or len(message) != 215 or len(raw) != 5417:
        raise SystemExit("incorrect wire or message length")
    txid = digest(b"QBTC/TXID/v1\0" + body)
    initial = [outpoint(genesis, 0) + previous]
    final = [outpoint(txid, i) + entry for i, entry in enumerate(outputs)]
    burned = (100 - 10 - 89) * 100_000_000
    for name, value in {
        "network_id": network, "genesis_tx_id": genesis,
        "alice_owner_id": owner(alice), "bob_owner_id": owner(bob),
        "previous_output": previous, "body": body, "spend_message": message,
        "transaction": raw, "tx_id": txid, "transport_id": digest(raw),
        "initial_records": b"".join(initial), "final_records": b"".join(final),
        "initial_state_hash": state_hash(network, 0, 0, initial),
        "final_state_hash": state_hash(network, 1, burned, final),
    }.items():
        check(name, value.hex())
    check("spend_context", context)
    check("burned_atomic_units", str(burned))
    if args.openssl:
        verify_signature(args.openssl, alice, message, signature, context)
    print("Wire version 1 transfer vector verified")


if __name__ == "__main__":
    main()
