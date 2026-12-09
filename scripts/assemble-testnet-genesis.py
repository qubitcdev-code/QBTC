#!/usr/bin/env python3
"""Assemble a public wire v2 handoff using an already verified QBTC node."""

import argparse
import hashlib
import ipaddress
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile


def require(condition, message):
    if not condition:
        raise ValueError(message)


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, "JSON contains a duplicate field")
        result[key] = value
    return result


def read_json(path):
    return json.loads(path.read_bytes(), object_pairs_hook=unique_object)


def fields(value, keys, name):
    require(isinstance(value, dict) and set(value) == set(keys), f"{name} has unexpected or missing fields")


def endpoint(value):
    require(isinstance(value, str), "endpoint must be a string")
    match = re.fullmatch(r"(\[[0-9a-fA-F:.]+\]|[a-zA-Z0-9.-]+):([0-9]{1,5})", value)
    require(match is not None, "endpoint must be HOST:PORT or [IPv6]:PORT")
    host, port_text = match.groups()
    port = int(port_text)
    require(1 <= port <= 65535, "endpoint port must be between 1 and 65535")
    if host.startswith("["):
        address = ipaddress.IPv6Address(host[1:-1])
        address = address.ipv4_mapped or address
    else:
        host = host.lower().removesuffix(".")
        try:
            address = ipaddress.IPv4Address(host)
        except ipaddress.AddressValueError:
            require(len(host) <= 253 and not re.fullmatch(r"[0-9.]+", host) and all(
                re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label) for label in host.split(".")
            ), "endpoint must use a valid DNS name or IP address")
            return f"{host}:{port}"
    require(not (address.is_unspecified or address.is_multicast or address == ipaddress.IPv4Address("255.255.255.255")),
            "endpoint must be a unicast address")
    return f"[{address.compressed}]:{port}" if address.version == 6 else f"{address}:{port}"


def public_operators(entries):
    require(isinstance(entries, list) and len(entries) == 4, "provide exactly four operators")
    operators = []
    for entry in entries:
        fields(entry, ("identity", "endpoint"), "operator")
        identity = entry["identity"]
        fields(identity, ("node_id", "validator"), "operator identity")
        node_id = identity["node_id"]
        require(isinstance(node_id, str) and re.fullmatch(r"[0-9a-f]{40}", node_id),
                "node ID must be 40 lowercase hexadecimal characters")
        validator = identity["validator"]
        fields(validator, ("public_key", "power"), "validator")
        require(isinstance(validator["public_key"], str), "validator public key must be a string")
        require(type(validator["power"]) is int and validator["power"] == 1, "validator voting power must be 1")
        operators.append({"node_id": node_id, "endpoint": endpoint(entry["endpoint"]), "validator": validator})
    for values, name in (
        ([row["node_id"] for row in operators], "node ID"),
        ([row["endpoint"] for row in operators], "endpoint"),
        ([row["validator"]["public_key"] for row in operators], "validator public key"),
    ):
        require(len(set(values)) == 4, f"duplicate {name}")
    return sorted(operators, key=lambda row: row["node_id"])


def encode(document):
    return (json.dumps(document, sort_keys=True, indent=2, allow_nan=False) + "\n").encode()


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def node(binary, *args):
    result = subprocess.run([binary, *args], capture_output=True, timeout=30, check=False)
    require(result.returncode == 0, f"qbtc-node {args[0]} rejected the input: {result.stderr.decode(errors='replace').strip()}")
    return result.stdout


def assemble(args):
    roster = read_json(args.roster)
    fields(roster, ("genesis_time", "allocations", "operators"), "roster")
    operators = public_operators(roster["operators"])
    template = read_json(args.params_from)
    require(isinstance(template, dict) and type(template.get("protocol_version")) is int
            and template["protocol_version"] == 2 and type(template.get("initial_height")) is int
            and template["initial_height"] == 1 and "consensus_params" in template,
            "parameter source must be a wire v2 manifest at initial height 1")
    manifest = encode({
        "protocol_version": 2, "initial_height": 1, "genesis_time": roster["genesis_time"],
        "allocations": roster["allocations"], "consensus_params": template["consensus_params"],
        "validators": sorted((row["validator"] for row in operators), key=lambda row: row["public_key"]),
    })
    peers = {row["node_id"]: f'{row["node_id"]}@{row["endpoint"]}' for row in operators}
    plan = encode({
        "observer_peers": ",".join(peers.values()),
        "validators": [{
            **row,
            "peers": ",".join(peer for node_id, peer in peers.items() if node_id != row["node_id"]),
        } for row in operators],
    })
    manifest_digest, peer_digest = sha256(manifest), sha256(plan)
    if args.expected_manifest_sha256 is not None:
        require(manifest_digest == args.expected_manifest_sha256, "manifest SHA-256 differs from the agreed digest")
    if args.expected_peer_plan_sha256 is not None:
        require(peer_digest == args.expected_peer_plan_sha256, "peer plan SHA-256 differs from the agreed digest")

    binary = args.bin.resolve()
    with tempfile.TemporaryDirectory(prefix="qbtc-genesis-") as temporary:
        path = Path(temporary) / "manifest.json"
        path.write_bytes(manifest)
        genesis = node(binary, "genesis", "--manifest", path)
    chain_id = json.loads(genesis)["chain_id"]
    build = json.loads(node(binary, "version"))
    receipt = encode({
        "build": build, "chain_id": chain_id, "manifest_sha256": manifest_digest,
        "genesis_sha256": sha256(genesis), "peer_plan_sha256": peer_digest,
    })
    args.output.mkdir()
    for name, data in (
        ("testnet-manifest.json", manifest), ("genesis.json", genesis),
        ("peer-plan.json", plan), ("handoff.json", receipt),
    ):
        with (args.output / name).open("xb") as stream:
            stream.write(data)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin", type=Path, required=True, help="verified qbtc-node executable")
    parser.add_argument("--roster", type=Path, required=True, help="public operator roster and explicit allocations")
    parser.add_argument("--params-from", type=Path, required=True, help="wire v2 manifest supplying consensus parameters")
    parser.add_argument("--output", type=Path, required=True, help="new output directory")
    parser.add_argument("--expected-manifest-sha256", help="independently agreed manifest digest")
    parser.add_argument("--expected-peer-plan-sha256", help="independently agreed peer plan digest")
    try:
        assemble(parser.parse_args())
    except (ValueError, OSError, KeyError, subprocess.TimeoutExpired) as error:
        print(f"assemble-testnet-genesis: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
