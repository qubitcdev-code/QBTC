"""Check the QBTC reference transfer with Python and optional OpenSSL."""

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


def output(amount, public_key, width):
    return amount.to_bytes(width, "little") + b"\x01" + owner(public_key)


def state_hash(version, width, network, height, burned, records):
    return digest(
        tag("STATE", version) + network + pack("<Q", height) + burned.to_bytes(width, "little")
        + pack("<Q", len(records))
        + b"".join(records)
    )


def tag(domain, version):
    return f"QBTC/{domain}/v{version}\0".encode("ascii")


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
    parser.add_argument("--wire-version", type=int, choices=(1, 2), default=2)
    args = parser.parse_args()
    version = args.wire_version
    scale, width = {1: (10**8, 8), 2: (10**18, 16)}[version]
    path = Path(__file__).resolve().parents[1] / "testdata" / f"transfer-v{version}.json"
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
    genesis = digest(tag("GENESIS", version) + network)
    previous = output(100 * scale, alice, width)
    outputs = [output(10 * scale, bob, width), output(89 * scale, alice, width)]
    body = (
        pack("<H", version) + network + pack("<H", 1) + outpoint(genesis, 0)
        + pack("<H", len(outputs)) + b"".join(outputs)
    )
    message = tag("SPEND", version) + body + pack("<I", 0) + previous
    context = f"QBTC/TX/v{version}"
    raw = body + alice + signature
    sizes = {1: (156, 215, 5417), 2: (172, 239, 5433)}
    if (len(body), len(message), len(raw)) != sizes[version]:
        raise SystemExit("incorrect wire or message length")
    txid = digest(tag("TXID", version) + body)
    initial = [outpoint(genesis, 0) + previous]
    final = [outpoint(txid, i) + entry for i, entry in enumerate(outputs)]
    burned = (100 - 10 - 89) * scale
    for name, value in {
        "network_id": network, "genesis_tx_id": genesis,
        "alice_owner_id": owner(alice), "bob_owner_id": owner(bob),
        "previous_output": previous, "body": body, "spend_message": message,
        "transaction": raw, "tx_id": txid, "transport_id": digest(raw),
        "initial_records": b"".join(initial), "final_records": b"".join(final),
        "initial_state_hash": state_hash(version, width, network, 0, 0, initial),
        "final_state_hash": state_hash(version, width, network, 1, burned, final),
    }.items():
        check(name, value.hex())
    check("spend_context", context)
    check("burned_atomic_units", str(burned))
    if args.openssl:
        verify_signature(args.openssl, alice, message, signature, context)
    print(f"Wire version {version} transfer vector verified")


if __name__ == "__main__":
    main()
