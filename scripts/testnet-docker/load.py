#!/usr/bin/env python3
"""Run the sustained QBTC workload on an existing four-container network."""

import argparse
import base64
from collections import defaultdict, deque
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import fcntl
import json
import os
from pathlib import Path
import signal
import subprocess
import tarfile
import tempfile
import time

import bootstrap as docker_fixture
import workload as load


def inspect(name):
    return json.loads(docker_fixture.docker("inspect", name))[0]


class DockerProcess:
    def __init__(self, node):
        current = inspect(node["container"])
        assert current["Id"] == node["container_id"] and current["State"]["Running"]
        self.node = node
        self.pid = current["State"]["Pid"]
        assert self.pid > 1
        self.exit_code = None

    def poll(self):
        if self.exit_code is not None:
            return self.exit_code
        return None if Path(f"/proc/{self.pid}/stat").is_file() else -1

    def terminate(self):
        docker_fixture.docker("stop", "--time", "20", self.node["container"])
        current = inspect(self.node["container"])
        assert current["Id"] == self.node["container_id"] and not current["State"]["Running"]
        self.exit_code = current["State"]["ExitCode"]


def restart_container(node):
    docker_fixture.docker("start", node["container"])
    node["process"] = DockerProcess(node)
    node["active"] = True


def read_log_sizes(nodes):
    result = load.run(["sudo", "-n", "stat", "-c", "%s", *(node["log_path"] for node in nodes)])
    return {node["name"]: int(size) for node, size in zip(nodes, result.splitlines(), strict=True)}


def resource_sampler():
    previous = {}
    frequency = os.sysconf("SC_CLK_TCK")
    page_size = os.sysconf("SC_PAGE_SIZE")

    def sample(nodes, stream, elapsed):
        processes = []
        for node in nodes:
            if not node["active"] or node["process"].poll() is not None:
                continue
            pid = node["process"].pid
            # Fields after the parenthesized command begin at proc stat field 3.
            fields = Path(f"/proc/{pid}/stat").read_text().rsplit(") ", 1)[1].split()
            cpu = (int(fields[11]) + int(fields[12])) / frequency
            prior = previous.get(pid)
            percent = 0.0 if prior is None else 100 * (cpu - prior[1]) / (elapsed - prior[0])
            previous[pid] = elapsed, cpu
            processes.append({"name": node["name"], "pid": pid, "rss_kib": int(fields[21]) * page_size // 1024,
                              "cpu_seconds": cpu, "ps_percent_cpu": percent})
        load.append(stream, {"elapsed_seconds": round(elapsed, 3), "time_utc": load.utc(), "processes": processes})

    return sample


def read(path):
    return json.loads(path.read_bytes())


def snapshot(node):
    response = load.rpc(node, "abci_query", path='"/state"')["response"]
    assert int(response.get("code", 0)) == 0
    return base64.b64decode(response["value"], validate=True)


def verified_snapshots(binary, manifest, nodes, chain_id, target, out, prefix):
    with ThreadPoolExecutor(max_workers=4) as pool:
        batch = docker_fixture.await_value(lambda: list(pool.map(snapshot, nodes)),
                                          lambda raw: len(set(raw)) == 1 and json.loads(raw[0])["execution_height"] >= target,
                                          "four same-height snapshots were not available", 100)
        height = json.loads(batch[0])["execution_height"]
        paths = []
        for node, raw in zip(nodes, batch, strict=True):
            path = out / f'{prefix}{node["name"]}-snapshot.json'
            path.write_bytes(raw)
            paths.append(path)
        docker_fixture.await_value(lambda: all(load.synced(node, chain_id, height + 1) for node in nodes), bool,
                                   "all four signed successors were not available")

        def verify(pair):
            node, path = pair
            return json.loads(load.run([binary, "verify-snapshot", "--manifest", manifest, "--rpc", node["rpc"],
                                        "--snapshot", path], timeout=120))

        receipts = list(pool.map(verify, zip(nodes, paths, strict=True)))
    assert all(proof == receipts[0] for proof in receipts)
    assert receipts[0]["chain_id"] == chain_id and receipts[0]["execution_height"] == height
    return json.loads(batch[0]), receipts


def fund(binary, planner, chain, manifest, nodes, chain_id, out, initial):
    wallet_dir = out / "wallets"
    wallet_dir.mkdir()
    sender = read(manifest)["allocations"][0]["owner_id"]
    candidates = [entry for entry in initial["utxos"] if entry["owner_id"] == sender and int(entry["amount"]) > 72 * 10**18]
    funding, = candidates
    owners = []
    for index in range(8):
        wallet = wallet_dir / f"payer-{index}.key"
        owner = json.loads(load.run([binary, "wallet-init", "--wallet", wallet]))["owner_id"]
        wallet.rename(wallet_dir / f"{owner}.key")
        owners.append(owner)
    recipients = [json.loads(load.run([binary, "wallet-init", "--wallet", wallet_dir / f"recipient-{i}.key"]))["owner_id"]
                  for i in range(2)]
    assert len(set([*owners, *recipients, sender])) == 11
    load.save(out / "funding-input.json", funding)
    load.save(out / "load-owners.json", {"payers": owners, "recipients": recipients})
    load.save(out / "funding-owners.json", owners)
    tx = json.loads(load.run([planner, "fund", manifest, out / "funding-input.json", chain / "wallets/sender.key",
                              out / "funding-owners.json"]))
    load.save(out / "funding-transaction.json", tx)
    response = load.rpc(nodes[0], "broadcast_tx_sync", post=True, tx=tx["raw"])
    assert int(response["code"]) == 0 and response["hash"].lower() == tx["hash"], response
    tx_result = docker_fixture.await_value(lambda: load.rpc(nodes[0], "tx", hash="0x" + tx["hash"], prove="false"),
                                         lambda value: value["hash"].lower() == tx["hash"], "funding did not reach a block")
    assert int(tx_result["tx_result"]["code"]) == 0
    height = int(tx_result["height"])
    state, receipts = verified_snapshots(binary, manifest, nodes, chain_id, height, out, "baseline-")
    assert state["burned_fees"] == initial["burned_fees"] and state["genesis_supply"] == initial["genesis_supply"]
    before = {(item["tx_id"], item["index"]): item for item in initial["utxos"]}
    before.pop((funding["tx_id"], funding["index"]))
    expected = [{"tx_id": tx["id"], "index": i, "owner_id": owner, "amount": str(9 * 10**18), "condition_type": 1}
                for i, owner in enumerate(owners)]
    after = {(item["tx_id"], item["index"]): item for item in state["utxos"]}
    assert len(after) == len(before) + 9 and all(after.get(key) == item for key, item in before.items())
    assert all(after[(item["tx_id"], item["index"])] == item for item in expected)
    change = after[(tx["id"], 8)]
    assert change["owner_id"] == sender and int(change["amount"]) == int(funding["amount"]) - 72 * 10**18
    load.save(out / "baseline.json", {"state": state, "snapshot_receipts": receipts, "funding_height": height})
    load.save(out / "lane-inputs.json", expected)
    plan = load.run([planner, "plan", manifest, out / "lane-inputs.json", wallet_dir, *recipients])
    return [deque(lane) for lane in json.loads(plan)], state, expected


def audit(binary, manifest, nodes, chain_id, confirmed, baseline, inputs, out):
    state, receipts = verified_snapshots(binary, manifest, nodes, chain_id, max(tx["height"] for tx in confirmed), out, "")

    def outputs(snapshot_state):
        return {(row["tx_id"], row["index"]): (row["owner_id"], int(row["amount"]), row["condition_type"])
                for row in snapshot_state["utxos"]}

    expected = outputs(baseline)
    positions = {row["owner_id"]: (row["tx_id"], row["index"]) for row in inputs}
    fees = sum(tx["fee"] for tx in confirmed)
    for tx in confirmed:
        owner, previous, kind = expected.pop(positions[tx["payer"]])
        assert owner == tx["payer"] and kind == 1
        change = previous - tx["amount"] - tx["fee"]
        assert change > 0
        expected[(tx["id"], 0)] = (tx["recipient"], tx["amount"], 1)
        positions[owner] = (tx["id"], 1)
        expected[positions[owner]] = (owner, change, 1)
    assert len(outputs(state)) == len(state["utxos"]) and outputs(state) == expected
    assert int(state["burned_fees"]) == int(baseline["burned_fees"]) + fees
    by_owner = defaultdict(int)
    for owner, amount, _ in expected.values():
        by_owner[owner] += amount
    assert sum(by_owner.values()) + int(state["burned_fees"]) == int(state["genesis_supply"]) == 100 * 10**18
    receipt = receipts[0]
    assert receipt["app_hash"] == state["app_hash"] and receipt["unspent_count"] == len(expected)
    data = {"height": state["execution_height"], "app_hash": receipt["app_hash"], "results_hash": receipt["results_hash"],
            "snapshot_receipts": receipts, "verified_nodes": len(receipts), "workload_fee_atomic": str(fees),
            "cumulative_fee_atomic": state["burned_fees"], "baseline_fee_atomic": baseline["burned_fees"],
            "unspent_atomic": str(sum(by_owner.values())), "utxos": len(expected),
            "balances_atomic": {key: str(value) for key, value in sorted(by_owner.items())}}
    load.save(out / "audit.json", data)
    return data


def verify_outage_confirmations(nodes, confirmed, restarts):
    for restart in restarts:
        online = [node for node in nodes if node["name"] != restart["node"]]
        expected_signers = sorted(node["validator_address"] for node in online)
        successors = defaultdict(int)
        for tx in confirmed:
            height = tx["height"] + 1
            if (restart["stopped_at"] <= tx["confirmed_at"] < restart["start_requested_at"]
                    and height > restart["height_at_stop"]):
                successors[height] += 1

        proofs = []
        for height, count in sorted(successors.items()):
            commit = load.rpc(online[0], "commit", height=height)["signed_header"]["commit"]
            assert int(commit["height"]) == height
            signers = sorted(signature["validator_address"].lower() for signature in commit["signatures"]
                             if int(signature["block_id_flag"]) == 2)
            if signers == expected_signers:
                proofs.append({"height": height, "block_hash": commit["block_id"]["hash"].lower(),
                               "signers": signers, "confirmed_transfers": count})
        restart["offline_successors"] = proofs
        restart["confirmed_while_offline"] = sum(proof["confirmed_transfers"] for proof in proofs)
        if not proofs:
            raise RuntimeError(f'{restart["node"]}: no transfer confirmed by the three validators during the outage')
        assert restart["new_pid"] != restart["old_pid"]
        assert restart["height_after"] >= restart["restart_height"]


@contextmanager
def lock(chain):
    with (chain / ".load.lock").open("a") as handle:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield


def interrupt(*_):
    raise InterruptedError("received a termination signal")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("chain", type=Path)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--archive-sha256", type=docker_fixture.sha256_argument,
                        default=docker_fixture.DEFAULT_ARCHIVE_SHA256,
                        help="trusted archive digest used to bootstrap the fixture")
    parser.add_argument("--planner", type=Path, required=True)
    parser.add_argument("--quick", action="store_true", help="use the 100-second smoke schedule")
    args = parser.parse_args()
    if not __debug__:
        parser.error("run without Python optimization so verification assertions remain enabled")
    os.umask(0o077)
    docker_fixture.use_direct_rpc()
    signal.signal(signal.SIGTERM, interrupt)
    chain = args.chain.resolve()
    with lock(chain):
        rehearse(chain, args.archive.resolve(), args.planner.resolve(), args.quick, args.archive_sha256)


def rehearse(chain, archive, planner, quick, expected_digest):
    archive_digest = docker_fixture.verified_archive_digest(archive, expected_digest)
    origin = read(chain / "result.json")
    assert origin["status"] == "PASS" and origin["archive_sha256"] == archive_digest
    chain_id = origin["chain_id"]
    manifest = chain / "manifest.json"
    assert load.digest(manifest) == origin["manifest_sha256"]
    binary = chain / "image/qbtc-node"
    with tarfile.open(archive) as package:
        assert package.extractfile(archive.stem + "/qbtc-node").read() == binary.read_bytes()
    inventory = read(chain / "nodes.json")
    assert len(inventory) == len({row["id"] for row in inventory}) == 4
    network = origin["network"]
    bridge, = json.loads(docker_fixture.docker("network", "inspect", network))
    assert bridge["Internal"] and bridge["Driver"] == "bridge"
    assert set(bridge["Containers"]) == {row["id"] for row in inventory}
    nodes = []
    for index, row in enumerate(inventory, 1):
        current = inspect(row["name"])
        assert current["Id"] == row["id"] and current["Image"] == origin["image_id"] and current["State"]["Running"]
        assert current["HostConfig"]["LogConfig"]["Type"] == "json-file" and current["LogPath"]
        assert not current["HostConfig"]["PortBindings"]
        networks = current["NetworkSettings"]["Networks"]
        assert set(networks) == {network}
        assert row["rpc"] == f'http://{networks[network]["IPAddress"]}:26657'
        status = load.rpc(row, "status")
        assert status["node_info"]["network"] == chain_id
        validator_address = status["validator_info"]["address"].lower()
        assert validator_address == row["validator_address"]
        node = {"name": f"validator-{index}", "id": status["node_info"]["id"], "container": row["name"],
                "container_id": row["id"], "home": Path(row["home"]), "rpc": row["rpc"],
                "active": True, "log_path": current["LogPath"], "validator_address": validator_address}
        node["process"] = DockerProcess(node)
        nodes.append(node)
    assert len({node["id"] for node in nodes}) == 4
    assert len({node["validator_address"] for node in nodes}) == 4
    out = Path(tempfile.mkdtemp(prefix="load-", dir=chain))
    print(f"DOCKER_LOAD_DIR={out}", flush=True)
    records = {"status": "FAIL", "candidate": origin["build"], "chain_id": chain_id, "archive_sha256": origin["archive_sha256"],
               "network": origin["network"], "manifest_sha256": load.digest(manifest), "evidence_directory": str(out)}
    try:
        minimum = min(load.status(node, chain_id)[0] for node in nodes)
        initial, proofs = verified_snapshots(binary, manifest, nodes, chain_id, minimum, out, "pre-funding-")
        load.save(out / "pre-funding.json", {"state": initial, "snapshot_receipts": proofs})
        lanes, baseline, inputs = fund(binary, planner, chain, manifest, nodes, chain_id, out, initial)
        records["baseline_heights"] = [load.status(node, chain_id)[0] for node in nodes]
        assert min(records["baseline_heights"]) > baseline["execution_height"]
        schedule = load.QUICK if quick else load.FULL
        confirmed = load.run_workload(nodes, lanes, out, chain_id, records, schedule,
                                      start_process=restart_container, sample_resources=resource_sampler(),
                                      read_log_sizes=read_log_sizes)
        load.summarize(out, records, confirmed, schedule)
        records["audit"] = audit(binary, manifest, nodes, chain_id, confirmed, baseline, inputs, out)
        verify_outage_confirmations(nodes, confirmed, records["restarts"])
        assert all(value >= 0 for value in records["log_growth_bytes"].values())
        records["status"] = "PASS"
    except (Exception, KeyboardInterrupt) as error:
        records["error"] = f"{type(error).__name__}: {error}"
        raise
    finally:
        restoration_errors = []
        for node in nodes:
            try:
                current = inspect(node["container"])
                if current["Id"] == node["container_id"] and not current["State"]["Running"]:
                    restart_container(node)
            except (RuntimeError, OSError, subprocess.TimeoutExpired) as error:
                restoration_errors.append(f'{node["name"]}: {error}')
        records["restoration_errors"] = restoration_errors
        if restoration_errors:
            records["status"] = "FAIL"
        load.save(out / "result.json", records)
    assert records["status"] == "PASS"
    print(f"PASS: {out / 'result.json'}", flush=True)


if __name__ == "__main__":
    main()
