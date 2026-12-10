#!/usr/bin/env python3
"""Run the signed QBTC Linux package in four Docker containers on a private bridge."""

import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import time
from urllib.parse import urlencode
from urllib.request import urlopen


DEFAULT_ARCHIVE_SHA256 = "f04d3c432f336a1e92b8eaf7922edda3faa9abd0766c6af35048cd397031e8c1"
QBTC = 10**18


def sha256_argument(value):
    if not re.fullmatch(r"[0-9a-fA-F]{64}", value):
        raise argparse.ArgumentTypeError("expected a 64-digit hexadecimal SHA-256")
    return value.lower()


def verified_archive_digest(archive, expected):
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    if digest != expected:
        raise ValueError(f"archive SHA-256 differs from the trusted digest: {digest}")
    sidecar = archive.with_suffix(".tar.sha256").read_text().split()
    if sidecar != [digest, archive.name]:
        raise ValueError("archive SHA-256 sidecar does not match the verified file")
    return digest


def use_direct_rpc():
    # The harness and its child processes only contact the private Docker bridge.
    os.environ["no_proxy"] = os.environ["NO_PROXY"] = "*"


def run(args, *, timeout=60):
    process = subprocess.run(list(map(str, args)), capture_output=True, timeout=timeout)
    if process.returncode:
        raise RuntimeError(f'{args[:3]} exited {process.returncode}: {process.stderr.decode(errors="replace")}')
    return process.stdout


def docker(*args, timeout=60):
    return run(["sudo", "-n", "docker", *args], timeout=timeout)


def save(path, data):
    path.write_text(json.dumps(data, indent=2) + "\n")


def await_value(read, ready, label, seconds=75):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        try:
            value = read()
            if ready(value):
                return value
        except (OSError, RuntimeError):
            pass
        time.sleep(0.25)
    raise TimeoutError(label)


def rpc(node, method, **params):
    suffix = "?" + urlencode(params) if params else ""
    with urlopen(node["rpc"] + "/" + method + suffix, timeout=3) as response:
        data = json.load(response)
    if "error" in data:
        raise RuntimeError(f'{method}: {data["error"]}')
    return data["result"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", type=Path)
    parser.add_argument("--workspace", type=Path, required=True)
    parser.add_argument("--archive-sha256", type=sha256_argument, default=DEFAULT_ARCHIVE_SHA256,
                        help="trusted archive digest from the candidate readiness record")
    args = parser.parse_args()
    if not __debug__:
        parser.error("run without Python optimization so verification assertions remain enabled")
    os.umask(0o077)
    use_direct_rpc()
    root = Path(tempfile.mkdtemp(prefix="run-", dir=args.workspace.resolve()))
    print(f"DOCKER_RUN_DIR={root}", flush=True)
    rehearse(args.archive.resolve(), root, args.archive_sha256)


def rehearse(archive, root, expected_digest):
    digest = verified_archive_digest(archive, expected_digest)
    context = root / "image"
    context.mkdir()
    binary = context / "qbtc-node"
    with tarfile.open(archive) as package:
        build_info = json.load(package.extractfile(f"{archive.stem}/BUILD-INFO.json"))
        version, revision = build_info["version"], build_info["revision"]
        assert build_info["target"] == "linux-amd64"
        assert re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+-testnet\.[0-9]+", version)
        assert re.fullmatch(r"[0-9a-f]{40}", revision)
        assert archive.stem == f"qbtc-node-{version}-linux-amd64"
        binary.write_bytes(package.extractfile(f"{archive.stem}/qbtc-node").read())
        manifest = json.load(package.extractfile(f"{archive.stem}/genesis/testdata/devnet-v2.json"))
    binary.chmod(0o755)
    build = json.loads(run([binary, "version"]))
    assert build == {"version": version, "revision": revision}
    assert manifest["protocol_version"] == 2
    uid_gid = f"{os.getuid()}:{os.getgid()}"
    suffix = root.name.removeprefix("run-")
    network = f"qbtc-v2-{suffix}"
    image = f"qbtc-local:{version}-{suffix}"
    with tempfile.TemporaryDirectory(prefix="qbtc-docker-rootfs-") as temp:
        rootfs = Path(temp) / "rootfs.tar"
        with tarfile.open(rootfs, "w") as filesystem:
            filesystem.add(binary, arcname="qbtc-node")
        docker("import", "--platform", "linux/amd64", "--change", 'ENTRYPOINT ["/qbtc-node"]',
               "--change", f"LABEL org.opencontainers.image.version={version}",
               "--change", f"LABEL org.opencontainers.image.revision={revision}", rootfs, image, timeout=180)
    info = json.loads(docker("image", "inspect", image))[0]
    assert (info["Os"], info["Architecture"]) == ("linux", "amd64")
    assert json.loads(docker("run", "--rm", "--network", "none", "--platform", "linux/amd64", image, "version")) == build

    wallet_dir = root / "wallets"
    wallet_dir.mkdir()
    sender_key = wallet_dir / "sender.key"
    recipient_key = wallet_dir / "recipient.key"
    sender, recipient = [json.loads(run([binary, "wallet-init", "--wallet", key]))["owner_id"]
                         for key in (sender_key, recipient_key)]
    docker("network", "create", "--driver", "bridge", "--internal", network)
    bridge = json.loads(docker("network", "inspect", network))[0]
    assert bridge["Internal"] and bridge["Driver"] == "bridge"
    subnet = ipaddress.ip_network(bridge["IPAM"]["Config"][0]["Subnet"])
    entries, nodes = [], []
    for index in range(1, 5):
        home = root / f"validator-{index}"
        identity = json.loads(run([binary, "validator-init", "--home", home]))
        entries.append(identity["validator"])
        address = str(subnet.network_address + 20 + index)
        nodes.append({"name": f"{network}-validator-{index}", "home": home, "id": identity["node_id"],
                      "ip": address, "rpc": f"http://{address}:26657"})
    manifest["genesis_time"] = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    manifest["allocations"] = [{"amount": str(100 * QBTC), "condition_type": 1, "owner_id": sender}]
    manifest["validators"] = sorted(entries, key=lambda entry: entry["public_key"])
    manifest_path = root / "manifest.json"
    save(manifest_path, manifest)
    genesis = run([binary, "genesis", "--manifest", manifest_path])
    chain_id = json.loads(genesis)["chain_id"]

    def status(node):
        data = rpc(node, "status")
        assert data["node_info"]["network"] == chain_id and data["node_info"]["id"] == node["id"]
        return data

    def wait_height(node, height):
        return await_value(lambda: status(node), lambda info: int(info["sync_info"]["latest_block_height"]) >= height
                           and not info["sync_info"]["catching_up"], f'{node["name"]} did not catch up')

    def tip(node):
        return int(status(node)["sync_info"]["latest_block_height"])

    def verify(node, *args):
        proof = json.loads(run([binary, "verify", "--manifest", manifest_path, "--rpc", node["rpc"], *args]))
        assert proof["chain_id"] == chain_id
        return proof

    def voters(node, height):
        commit = rpc(node, "commit", height=height)["signed_header"]["commit"]
        return sorted(s["validator_address"].lower() for s in commit["signatures"] if int(s["block_id_flag"]) == 2)

    def transfer(input_ref, amount, fee, total_fees):
        sent = json.loads(run([binary, "send", "--manifest", manifest_path, "--rpc", nodes[0]["rpc"],
                               "--wallet", sender_key, "--input", input_ref, "--to", recipient,
                               "--amount", str(amount), "--fee", str(fee)]))
        proof = await_value(lambda: verify(nodes[0], "--tx-hash", sent["transaction_hash"], "--owner-id", recipient),
                            lambda item: item["transaction_id"] == sent["transaction_id"], "transfer did not finalize")
        payment, = [item for item in proof["unspent_outputs"] if item["tx_id"] == sent["transaction_id"]]
        assert int(payment["amount"]) == amount and int(proof["burned_fees"]) == total_fees
        return {"submission": sent, "receipt": proof}

    def snapshot(node):
        response = rpc(node, "abci_query", path='"/state"')["response"]
        assert int(response.get("code", 0)) == 0
        return base64.b64decode(response["value"], validate=True)

    result = {"status": "FAIL", "build": build, "archive_sha256": digest, "image": image, "image_id": info["Id"],
              "manifest_sha256": hashlib.sha256(manifest_path.read_bytes()).hexdigest(),
              "network": network, "subnet": str(subnet), "chain_id": chain_id, "workspace": str(root)}
    started = []
    try:
        for node in nodes:
            (node["home"] / "config" / "genesis.json").write_bytes(genesis)
            peers = ",".join(f'{peer["id"]}@{peer["ip"]}:26656' for peer in nodes if peer is not node)
            docker("run", "--detach", "--name", node["name"], "--platform", "linux/amd64", "--user", uid_gid,
                   "--network", network, "--ip", node["ip"], "--read-only", "--cap-drop", "ALL",
                   "--log-driver", "json-file",
                   "--security-opt", "no-new-privileges", "--mount", f'type=bind,src={node["home"]},dst=/node',
                   image, "start", "--validator", "--home", "/node", "--rpc-listen", "0.0.0.0:26657",
                   "--p2p-listen", "0.0.0.0:26656", "--peers", peers)
            started.append(node)
        for node in nodes:
            state = wait_height(node, 4)
            assert int(state["validator_info"]["voting_power"]) == 1
            node["validator_address"] = state["validator_info"]["address"].lower()
        funding, = verify(nodes[0], "--height", "1", "--owner-id", sender)["unspent_outputs"]
        first = transfer(f'{funding["tx_id"]}:{funding["index"]}', 25 * QBTC, QBTC, QBTC)
        print(f'Large transfer confirmed at height {first["receipt"]["execution_height"]}.', flush=True)

        victim = nodes[3]
        initial = json.loads(docker("inspect", victim["name"]))[0]
        before_stop = max(tip(node) for node in nodes)
        docker("stop", "--time", "20", victim["name"])
        stopped = time.monotonic()
        assert docker("inspect", "--format", "{{.State.Running}} {{.State.ExitCode}}", victim["name"]).strip() == b"false 0"
        minimum = transfer(first["submission"]["transaction_id"] + ":1", 1, 2, QBTC + 2)
        outage_height = minimum["receipt"]["execution_height"] + 1
        assert outage_height > before_stop
        for node in nodes[:3]:
            wait_height(node, outage_height)
        signed_by = voters(nodes[0], outage_height)
        assert signed_by == sorted(node["validator_address"] for node in nodes[:3])
        assert docker("inspect", "--format", "{{.State.Running}}", victim["name"]).strip() == b"false"
        print(f'Minimum transfer confirmed at height {outage_height - 1} while the fourth container was stopped.', flush=True)

        restart_tip = max(tip(node) for node in nodes[:3])
        offline_seconds = round(time.monotonic() - stopped, 3)
        docker("start", victim["name"])
        restarted = time.monotonic()
        wait_height(victim, restart_tip)
        catch_up_seconds = round(time.monotonic() - restarted, 3)
        restarted_state = json.loads(docker("inspect", victim["name"]))[0]
        assert initial["Id"] == restarted_state["Id"] and initial["State"]["StartedAt"] != restarted_state["State"]["StartedAt"]

        def returning_vote():
            for height in range(restart_tip + 1, min(tip(victim), tip(nodes[0])) + 1):
                if victim["validator_address"] in voters(nodes[0], height):
                    return height
            return None

        vote_height = await_value(returning_vote, bool, "the restarted container's validator did not vote")
        verify(nodes[0], "--height", str(vote_height - 1))
        with ThreadPoolExecutor(max_workers=4) as pool:
            raw = await_value(lambda: list(pool.map(snapshot, nodes)), lambda batch: len(set(batch)) == 1
                              and json.loads(batch[0])["execution_height"] >= vote_height, "no same-height snapshots")
        view = json.loads(raw[0])
        height = view["execution_height"]
        balances = {owner: sum(int(item["amount"]) for item in view["utxos"] if item["owner_id"] == owner)
                    for owner in (sender, recipient)}
        assert balances == {sender: 74 * QBTC - 3, recipient: 25 * QBTC + 1}
        assert len(view["utxos"]) == 3 and int(view["burned_fees"]) == QBTC + 2
        assert sum(balances.values()) + int(view["burned_fees"]) == int(view["genesis_supply"]) == 100 * QBTC
        receipts = {}
        for node, data in zip(nodes, raw):
            path = root / (node["name"] + "-snapshot.json")
            path.write_bytes(data)
            wait_height(node, height + 1)
            receipts[node["name"]] = json.loads(run([binary, "verify-snapshot", "--manifest", manifest_path,
                                                   "--rpc", node["rpc"], "--snapshot", path]))
        fields = ("chain_id", "execution_height", "block_hash", "app_hash", "results_hash", "burned_fees")
        anchor = verify(nodes[0], "--height", str(height))
        assert anchor["app_hash"] == view["app_hash"]
        assert all(all(proof[field] == anchor[field] for field in fields) for proof in receipts.values())
        inventory = []
        for node in nodes:
            current = json.loads(docker("inspect", node["name"]))[0]
            assert current["State"]["Running"] and current["Image"] == info["Id"]
            assert not current["HostConfig"]["PortBindings"] and current["NetworkSettings"]["Networks"][network]["IPAddress"] == node["ip"]
            inventory.append({"name": node["name"], "id": current["Id"], "rpc": node["rpc"],
                              "p2p": node["ip"] + ":26656", "home": str(node["home"]),
                              "validator_address": node["validator_address"], "guest_pid": current["State"]["Pid"]})
        save(root / "nodes.json", inventory)
        save(root / "transfers.json", {"large": first, "minimum": minimum})
        save(root / "verified-snapshots.json", receipts)
        result.update({"status": "PASS", "large_height": first["receipt"]["execution_height"],
                       "minimum_height": minimum["receipt"]["execution_height"],
                       "recovery": {"validator": victim["name"], "same_container": True, "offline_seconds": offline_seconds,
                                    "three_vote_block_height": outage_height, "catch_up_seconds": catch_up_seconds,
                                    "returning_vote_height": vote_height},
                       "final_anchor": {field: anchor[field] for field in fields},
                       "balances_atomic": {"sender": str(balances[sender]), "recipient": str(balances[recipient])},
                       "unspent_outputs": len(view["utxos"])})
    finally:
        if result["status"] != "PASS" and started:
            docker("stop", "--time", "20", *(node["name"] for node in started), timeout=30)
        save(root / "result.json", result)
    print(f"PASS: {root / 'result.json'}", flush=True)


if __name__ == "__main__":
    main()
