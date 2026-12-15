#!/usr/bin/env python3
"""Rehearse QAL1 on a fresh internal Docker bridge on a Linux host."""

import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
import hashlib
from http.client import HTTPConnection
from ipaddress import IPv4Network
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import subprocess
import tempfile
import threading
import time

from bootstrap import docker, run, save


# Signals request cancellation at safe boundaries. In particular a successful
# docker create must register its cleanup callback before we unwind.
cancelled = False


def request_stop(signum, frame):
    global cancelled
    cancelled = True


def checkpoint():
    if cancelled:
        raise SystemExit("rehearsal interrupted")


def require(ok, message):
    if not ok:
        raise ValueError(message)


def subnet(text):
    network = IPv4Network(text)
    private = ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")
    if network.prefixlen != 24 or not any(network.subnet_of(IPv4Network(s)) for s in private):
        raise ValueError("expected a private IPv4 /24")
    return network


def rpc(address, method):
    conn = HTTPConnection(address, timeout=3)
    try:
        conn.request("GET", "/" + method)
        response = conn.getresponse()
        if response.status != 200:
            raise OSError(f"RPC HTTP status {response.status}")
        data = json.load(response)
        if "error" in data:
            raise OSError("RPC result unavailable")
        return data["result"]
    finally:
        conn.close()


def seconds(start):
    return round(time.monotonic() - start, 6)


def wait_for(read, label, timeout=90):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        checkpoint()
        try:
            value = read()
            if value:
                return value
        except OSError:
            pass
        time.sleep(0.15)
    raise TimeoutError(label)


def inventory(ids):
    return json.loads(docker("inspect", *ids))


def log_sizes(ids):
    paths = [item["LogPath"] for item in inventory(ids)]
    return list(map(int, run(["sudo", "-n", "stat", "-c", "%s", "--", *paths]).splitlines()))


def sample(ids, stop, start):
    records = []
    while not stop.is_set():
        rows = docker("stats", "--no-stream", "--format", "{{json .}}", *ids, timeout=20)
        for line in rows.splitlines():
            stat = json.loads(line)
            if stat["CPUPerc"] == "--":
                continue
            records.append(dict(seconds=seconds(start), name=stat["Name"],
                                cpu_percent=float(stat["CPUPerc"].rstrip("%")),
                                memory=stat["MemUsage"].split(" / ")[0]))
        stop.wait(0.25)
    return records


def verify_report(report, chain, height, owners, payments):
    asset = payments[0]["asset"]
    require(report["chain_id"] == chain and report["height"] == height, "wrong chain or height")
    require(report["native_supply"] == "200" and report["burned"] == "13", "native supply or fees")
    require(report["assets"] == {asset: "1000"}, "unexpected asset supply")
    expected = {owners[0]: {"native": "88", "assets": {asset: "751"}},
                owners[1]: {"native": "99", "assets": {asset: "249"}}}
    require(report["owners"] == expected, "ownership disagreement")
    receipts = [dict(height=p["height"], index=0, id=p["id"], fee=fee,
                     transport_hash=p["transport_hash"]) for p, fee in zip(payments, ("10", "2", "1"), strict=True)]
    require(report["transactions"] == receipts, "wrong transaction order or accounting")


OWNER_LABEL = "org.qbtc.rehearsal"


def inspect_owned(kind, name, owner, resource_id):
    """Verify ownership before use and again before removal by full ID."""
    pattern = r"sha256:[0-9a-f]{64}" if kind == "image" else r"[0-9a-f]{64}"
    require(re.fullmatch(pattern, resource_id), "invalid Docker resource ID")
    item, = json.loads(docker(kind, "inspect", resource_id))
    require(item["Id"] == resource_id, "Docker resource ID mismatch")
    config = item if kind == "network" else item["Config"]
    require((config.get("Labels") or {}).get(OWNER_LABEL) == owner, "foreign Docker resource")
    if kind == "image":
        require(item["RepoTags"] == [name + ":latest"], "unexpected image tags")
    elif kind == "network":
        require(item["Name"] == name, "unexpected network name")
    else:
        require(kind == "container" and item["Name"] == "/" + name, "unexpected container name")
    return item


def remove_owned(kind, name, owner, resource_id):
    inspect_owned(kind, name, owner, resource_id)
    if kind == "container":
        docker("rm", "-f", resource_id)
    else:
        docker(kind, "rm", resource_id)


def recover_creation(kind, name, owner, timed_out):
    # A CLI timeout can race a successful daemon operation. Allow delayed
    # visibility, but never guess ownership or report uncertain cleanup as done.
    options = [] if kind == "network" else ["--all"]
    for attempt in range(6 if timed_out else 1):
        if attempt:
            time.sleep(1)
        ids = docker(kind, "ls", *options, "--quiet", "--no-trunc",
                     "--filter", f"label={OWNER_LABEL}={owner}").decode().split()
        if ids:
            require(len(ids) == 1, "ambiguous Docker resource ownership")
            remove_owned(kind, name, owner, ids[0])
            return
    if timed_out:
        raise RuntimeError(f"cannot confirm cleanup of {kind} {name} ({OWNER_LABEL}={owner})")


def create_owned(stack, kind, name, *args, timeout=60):
    # Distinct labels also prevent containers inheriting the image's owner.
    owner = secrets.token_hex(16)
    command = {"image": ("build",), "network": ("network", "create"), "container": ("create",)}[kind]
    try:
        result = docker(*command, "--label", f"{OWNER_LABEL}={owner}", *args, timeout=timeout)
        if kind == "image":
            resource_id = docker("image", "inspect", "--format", "{{.Id}}", name).decode().strip()
        else:
            resource_id = result.decode().strip()
        item = inspect_owned(kind, name, owner, resource_id)
    except Exception as err:
        recover_creation(kind, name, owner, isinstance(err, subprocess.TimeoutExpired))
        raise
    stack.callback(remove_owned, kind, name, owner, resource_id)
    if kind == "network":
        require(item["Internal"] is True, "bridge must be internal")
    return resource_id


class Rehearsal:
    def __init__(self, binary, network, work, evidence):
        self.binary = binary
        self.network = network
        self.work = work
        self.evidence = evidence
        self.name = "qal1-" + secrets.token_hex(8)
        self.homes = work / "homes"
        self.wallets = [work / f"wallet{i}" for i in range(2)]
        self.addresses = [f"{network[10+i]}:{28657+2*i}" for i in range(5)]
        self.ids = []
        self.payments = []

    def provision(self, stack):
        self.owners = [json.loads(run([self.binary, "wallet-init", "--experimental", "--wallet", path]))["owner_id"]
                       for path in self.wallets]
        self.chain = run([self.binary, "init", "--experimental", "--root", self.homes,
                          "--owner", ",".join(self.owners)]).decode().strip()
        self.genesis = self.evidence / "genesis.json"
        shutil.copyfile(self.homes / "node0/config/genesis.json", self.genesis)
        self.validators = []
        for i in range(5):
            home = self.homes / f"node{i}"
            require((home / "config/genesis.json").read_bytes() == self.genesis.read_bytes(), "different genesis")
            if i < 4:
                pub = bytes.fromhex(json.loads((home / "qal1.json").read_text())["Validator"])
                self.validators.append(hashlib.sha256(pub).hexdigest()[:40])
            else:
                require(not (home / "validator").exists(), "unexpected observer signer")
        require(len(set(self.validators)) == 4, "duplicate validator")
        self.launch(stack)

    def launch(self, stack):
        context = self.work / "image"
        context.mkdir()
        shutil.copyfile(self.binary, context / "lab").chmod(0o755)
        (context / "Dockerfile").write_text('FROM scratch\nCOPY lab /lab\nENTRYPOINT ["/lab"]\n')
        checkpoint()
        image_id = create_owned(stack, "image", self.name, "--network=none", "-t", self.name, context, timeout=120)
        checkpoint()
        network_id = create_owned(stack, "network", self.name, "--internal", "--subnet", self.network, self.name)
        for i in range(5):
            checkpoint()
            name = f"{self.name}-{i}"
            cid = create_owned(stack, "container", name, "--name", name, "--network", network_id,
                               "--ip", self.network[10+i], "--user", f"{os.getuid()}:{os.getgid()}",
                               "--log-driver", "json-file", "--read-only", "--cap-drop=ALL",
                               "--mount", f"type=bind,source={self.homes}/node{i},target=/home",
                               image_id, "start", "--experimental", "--home", "/home",
                               "--docker-subnet", self.network)
            self.ids.append(cid)
        checkpoint()
        docker("start", *self.ids)
        self.check_containers()

    def check_containers(self):
        for i, item in enumerate(inventory(self.ids)):
            networks = item["NetworkSettings"]["Networks"]
            require(item["Id"] == self.ids[i] and item["State"]["Running"], "wrong container")
            require(not item["HostConfig"]["PortBindings"] and not item["HostConfig"]["PublishAllPorts"],
                    "published port")
            require(list(networks) == [self.name] and networks[self.name]["IPAddress"] == str(self.network[10+i]),
                    "unexpected network attachment")

    def tip(self, index):
        status = rpc(self.addresses[index], "status")
        require(status["node_info"]["network"] == self.chain, "different network")
        validator = status["validator_info"]
        if index == 4:
            require(int(validator["voting_power"]) == 0, "observer voting power")
        else:
            require(validator["address"].lower() == self.validators[index], "changed validator identity")
        sync = status["sync_info"]
        return 0 if sync["catching_up"] else int(sync["latest_block_height"])

    def ready(self, target, indices=range(5)):
        def synced():
            tips = [self.tip(index) for index in indices]
            return max(tips) if min(tips) >= target else 0
        return wait_for(synced, f"nodes did not reach {target}")

    def args(self, index, height):
        return ["--experimental", "--docker-subnet", self.network, "--genesis", self.genesis,
                "--rpc", "http://" + self.addresses[index], "--height", height]

    def report(self, index, height):
        return run([self.binary, "report", *self.args(index, height)], timeout=90)

    def pay(self, sender, units, fee):
        issuance = not self.payments
        anchor = self.tip(0) - 1
        args = [self.binary, "issue" if issuance else "transfer", *self.args(0, anchor),
                "--wallet", self.wallets[sender], "--quantity", units, "--fee", fee]
        if not issuance:
            args.extend(["--recipient", self.owners[1-sender], "--asset", self.payments[0]["asset"]])
        preview = json.loads(run(args))
        require(preview["status"] == "preview" and preview["chain_id"] == self.chain, "invalid preview")
        digest = preview["transport_hash"]
        require(re.fullmatch("[0-9a-f]{64}", digest), "invalid transaction hash")
        def submit():
            data = run([*args, "--submit"], timeout=90)
            return data, seconds(start)

        checkpoint()
        start = time.monotonic()
        with ThreadPoolExecutor(max_workers=1) as pool:
            pending = pool.submit(submit)

            def indexed():
                if pending.done():
                    pending.result()
                return rpc(self.addresses[4], "tx?hash=0x" + digest)
            found = wait_for(indexed, "observer did not index the transaction")
            inclusion = seconds(start)
            data, confirmation = pending.result()
        confirmed = json.loads(data)
        h = int(found["height"])
        require(h > anchor and found["hash"].lower() == digest, "observer inclusion mismatch")
        require(confirmed == dict(preview, status="confirmed", height=h), "confirmation mismatch")
        self.payments.append(dict(confirmed, observer_inclusion_s=inclusion, confirmation_s=confirmation))
        print(f"Confirmed {units} units at {h}, fee {fee}, elapsed {confirmation}s", flush=True)
        return h

    def exercise(self):
        self.ready(3)
        self.pay(0, 1000, 10)
        docker("stop", "-t", 15, self.ids[3])
        state = inventory([self.ids[3]])[0]["State"]
        require(not state["Running"] and state["ExitCode"] == 0, "unclean shutdown")
        baseline = self.ready(3, (0, 1, 2, 4))
        outage = self.pay(0, 250, 2)
        require(outage > baseline, "transfer must follow shutdown")
        self.ready(outage+1, (0, 1, 2, 4))
        proof = json.loads(self.report(4, outage))
        require(set(proof["voters"]) == set(self.validators[:3]), "unexpected outage quorum")
        save(self.evidence / "outage.json", proof)
        tip = self.ready(outage+1, (0, 1, 2, 4))
        started = time.monotonic()
        checkpoint()
        docker("start", self.ids[3])
        self.ready(tip)
        caught_up = seconds(started)
        self.check_containers()
        for h in range(tip+1, tip+21):
            self.ready(h+1)
            rejoined = json.loads(self.report(4, h))
            if self.validators[3] in rejoined["voters"]:
                break
        else:
            raise RuntimeError("validator did not resume voting")
        resumed = seconds(started)
        save(self.evidence / "rejoined.json", rejoined)
        height = self.pay(1, 1, 1)
        self.ready(height+1)
        reports = [self.report(i, height) for i in range(5)]
        require(len(set(reports)) == 1, "five authenticated reports differ")
        report = json.loads(reports[0])
        verify_report(report, self.chain, height, self.owners, self.payments)
        for i, data in enumerate(reports):
            (self.evidence / f"node{i}.json").write_bytes(data)
        require(not (self.homes / "node4/validator").exists(), "observer signer created")
        return dict(height=height, block_hash=report["block_hash"], app_hash=report["app_hash"],
                    results_hash=report["results_hash"], payments=self.payments, validators=self.validators,
                    chain_id=self.chain, stopped_at=baseline, recovery_target=tip, caught_up_s=caught_up,
                    resumed_vote_height=rejoined["height"], resumed_vote_s=resumed)

    def execute(self):
        with ExitStack() as stack:
            self.provision(stack)
            initial = log_sizes(self.ids)
            stop = threading.Event()
            with ThreadPoolExecutor(max_workers=1) as pool:
                sampler = pool.submit(sample, self.ids, stop, time.monotonic())
                try:
                    result = self.exercise()
                finally:
                    stop.set()
                samples = sampler.result()
            require({s["name"] for s in samples} == {f"{self.name}-{i}" for i in range(5)}, "missing samples")
            save(self.evidence / "samples.json", samples)
            final = log_sizes(self.ids)
            require(all(b >= a for a, b in zip(initial, final, strict=True)), "log truncation")
            result.update(log_growth_bytes=[b-a for a, b in zip(initial, final, strict=True)],
                          bridge=self.name, subnet=str(self.network), containers=self.ids)
            docker("stop", "-t", 15, *self.ids, timeout=100)
            require(all(item["State"]["ExitCode"] == 0 for item in inventory(self.ids)), "unclean exit")
        return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--subnet", type=subnet, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    require(re.fullmatch("[0-9a-f]{40}", args.revision), "expected full Git revision")
    signal.signal(signal.SIGTERM, request_stop)
    signal.signal(signal.SIGINT, request_stop)
    os.umask(0o077)
    binary = args.binary.resolve(strict=True)
    require(run([binary, "revision", "--experimental"]).decode().strip() == args.revision,
            "binary revision mismatch")
    evidence = args.evidence.resolve()
    evidence.mkdir()
    with tempfile.TemporaryDirectory(prefix=".qal1-", dir=evidence.parent) as directory:
        rehearsal = Rehearsal(binary, args.subnet, Path(directory), evidence)
        result = rehearsal.execute()
    checkpoint()
    result.update(revision=args.revision, binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),
                  harness_sha256=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
                  bootstrap_sha256=hashlib.sha256(Path(__file__).with_name("bootstrap.py").read_bytes()).hexdigest())
    save(evidence / "result.json", result)
    print(f"Five matching reports at height {result['height']}: {result['app_hash']}")


if __name__ == "__main__":
    main()
