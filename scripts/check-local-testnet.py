#!/usr/bin/env python3
"""Check four local QBTC validator endpoints without changing chain state."""

import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
import http.client
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit


def remaining(deadline):
    seconds = deadline - time.monotonic()
    if seconds <= 0:
        raise RuntimeError("deadline exceeded waiting for matching snapshots and advancing tips")
    return seconds


def endpoint(url):
    parts = urlsplit(url)
    address = ipaddress.ip_address(parts.hostname or "")
    if (parts.scheme != "http" or parts.username is not None or not parts.port
            or parts.path not in ("", "/") or parts.query or parts.fragment
            or not (address.is_loopback or address.is_private)
            or address.is_unspecified or address.is_multicast or "%" in parts.netloc):
        raise ValueError("expected a local HTTP RPC IP address with an explicit port")
    host = f"[{address}]" if address.version == 6 else str(address)
    return f"http://{host}:{parts.port}"


def rpc(url, path, deadline):
    parts = urlsplit(url)
    conn = http.client.HTTPConnection(parts.hostname, parts.port, timeout=remaining(deadline))
    try:
        conn.request("GET", "/" + path)
        response = conn.getresponse()
        if response.status != 200:
            raise RuntimeError(f"HTTP {response.status}")
        limit = 12 * 1024 * 1024
        data = response.read(limit + 1)
        if len(data) > limit:
            raise ValueError("RPC response too large")
        return json.loads(data)["result"]
    finally:
        conn.close()


def node(args, deadline, *command):
    env = {**os.environ, "NO_PROXY": "*", "no_proxy": "*"}
    result = subprocess.run([args.bin, *command, "--manifest", args.manifest],
                            capture_output=True, timeout=remaining(deadline), env=env)
    if result.returncode:
        raise RuntimeError(f"{command[0]} failed: {result.stderr.decode(errors='replace')[:300]}")
    return json.loads(result.stdout)


def status(url, deadline, chain):
    data = rpc(url, "status", deadline)
    info, sync, validator = data["node_info"], data["sync_info"], data["validator_info"]
    if info["network"] != chain or sync["catching_up"] is not False:
        raise ValueError("wrong network or catching up")
    if not re.fullmatch("[a-fA-F0-9]{40}", info["id"]) or str(validator["voting_power"]) != "1":
        raise ValueError("invalid node ID or voting power")
    return (info["id"].lower(), validator["address"].lower(), int(sync["latest_block_height"]))


def snapshot(url, deadline):
    response = rpc(url, "abci_query?path=%22/state%22", deadline)["response"]
    if int(response.get("code", 0)):
        raise ValueError("state query failed")
    return base64.b64decode(response["value"], validate=True)


def check(args):
    deadline = time.monotonic() + args.timeout
    urls = [endpoint(url) for url in args.rpc]
    if len(set(urls)) != 4:
        raise ValueError("four distinct RPC endpoints required")
    genesis = node(args, deadline, "genesis")
    chain = genesis["chain_id"]
    expected = {v["address"].lower() for v in genesis["validators"]}

    with ThreadPoolExecutor(max_workers=4) as pool, tempfile.TemporaryDirectory() as directory:
        def batch(function):
            def run(url):
                try:
                    return function(url)
                except (OSError, http.client.HTTPException, subprocess.TimeoutExpired,
                        ValueError, KeyError, TypeError, AttributeError, RuntimeError) as error:
                    raise RuntimeError(f"{url}: {error}") from error
            return list(pool.map(run, urls))

        def statuses():
            return batch(lambda url: status(url, deadline, chain))

        first = statuses()
        identities = [row[:2] for row in first]
        if len({row[0] for row in first}) != 4 or len(expected) != 4 or {row[1] for row in first} != expected:
            raise ValueError("duplicate node ID or validator set differs from genesis")
        initial = max(1, max(row[2] for row in first))
        while True:
            raw = batch(lambda url: snapshot(url, deadline))
            heights = [json.loads(data)["execution_height"] for data in raw]
            height = heights[0]
            if len(set(heights)) == 1 and height >= initial:
                if len(set(raw)) != 1:
                    raise ValueError("same-height snapshots differ")
                break
            time.sleep(min(0.2, remaining(deadline)))

        while True:
            latest = statuses()
            if [row[:2] for row in latest] != identities:
                raise ValueError("endpoint identity changed")
            if min(row[2] for row in latest) > height:
                break
            time.sleep(min(0.2, remaining(deadline)))

        path = Path(directory) / "snapshot.json"
        path.write_bytes(raw[0])
        proofs = batch(lambda url: node(args, deadline, "verify-snapshot", "--snapshot", path, "--rpc", url))
        receipt = proofs[0]
        fields = {"block_hash", "app_hash", "results_hash", "burned_fees", "unspent_count"}
        if (receipt["chain_id"] != chain or receipt["execution_height"] != height
                or not fields.issubset(receipt) or any(item != receipt for item in proofs)):
            raise ValueError("verified receipts incomplete or inconsistent")
        remaining(deadline)
        return {"healthy": True, "receipt": receipt, "nodes": [
            {"rpc": url, "node_id": identity, "validator": validator, "tip": tip}
            for url, (identity, validator, tip) in zip(urls, latest)]}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin", required=True)
    parser.add_argument("--manifest", required=True)
    parser.add_argument("--timeout", type=int, default=30)
    parser.add_argument("rpc", nargs=4)
    args = parser.parse_args()
    if not 1 <= args.timeout <= 600:
        parser.error("timeout must be between 1 and 600 seconds")
    try:
        print(json.dumps(check(args)))
    except (OSError, ValueError, TypeError, KeyError, AttributeError, RuntimeError,
            subprocess.TimeoutExpired) as error:
        print(json.dumps({"healthy": False, "error": str(error)}))
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
