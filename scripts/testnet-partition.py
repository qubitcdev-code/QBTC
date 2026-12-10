#!/usr/bin/env python3
"""Rehearse local QBTC network partitions using disposable nodes and TCP relays."""
import argparse
import base64
import contextlib
import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import selectors
import shutil
import signal
import socket
import socketserver
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import ProxyHandler, build_opener


QBTC = 10**18
DRAIN_SECONDS = 10
OBSERVE_SECONDS = 60
DIRECT_RPC = build_opener(ProxyHandler({}))


class RPCError(Exception):
    pass


class RelayHandler(socketserver.BaseRequestHandler):
    def handle(self):
        relay = self.server
        try:
            with relay.guard:
                if not relay.allowed:
                    return
                relay.clients.add(self.request)
            with socket.create_connection(relay.destination, timeout=2) as upstream:
                self.request.settimeout(None)
                upstream.settimeout(None)
                with selectors.DefaultSelector() as ready:
                    ready.register(self.request, selectors.EVENT_READ, upstream)
                    ready.register(upstream, selectors.EVENT_READ, self.request)
                    while True:
                        for source, _ in ready.select():
                            data = source.fileobj.recv(65536)
                            if not data:
                                return
                            source.data.sendall(data)
        except OSError:
            pass
        finally:
            with relay.guard:
                relay.clients.discard(self.request)


class Relay(socketserver.ThreadingTCPServer):
    daemon_threads = True
    request_queue_size = 16

    def __init__(self, destination):
        super().__init__(("127.0.0.1", 0), RelayHandler)
        self.destination = destination
        self.guard = threading.Lock()
        self.allowed = True
        self.clients = set()
        threading.Thread(target=self.serve_forever, daemon=True).start()

    def allow(self, allowed):
        with self.guard:
            self.allowed = allowed
            if not allowed:
                for client in self.clients:
                    with contextlib.suppress(OSError):
                        client.shutdown(socket.SHUT_RDWR)


def rpc(node, method, **params):
    suffix = "?" + urlencode(params) if params else ""
    try:
        with DIRECT_RPC.open(f'{node["rpc"]}/{method}{suffix}', timeout=3) as reply:
            payload = json.load(reply)
    except HTTPError as error:
        with error:
            payload = json.load(error)
        if "error" not in payload:
            raise
    if "error" in payload:
        raise RPCError(payload["error"])
    return payload["result"]


def wait(description, condition, seconds=150):
    end = time.monotonic() + seconds
    last = None
    while time.monotonic() < end:
        try:
            result = condition()
            if result:
                return result
        except OSError as error:
            last = error
        time.sleep(0.4)
    raise TimeoutError(f'{description} timed out: {last}')


def status(node):
    result = rpc(node, "status")
    assert result["node_info"]["id"] == node["id"]
    assert int(result["validator_info"]["voting_power"]) == 1
    sync = result["sync_info"]
    return {"pid": node["process"].pid, "height": int(sync["latest_block_height"]), "catching_up": sync["catching_up"],
            "chain_id": result["node_info"]["network"], "validator_address": result["validator_info"]["address"]}


def statuses(nodes):
    assert all(node["process"].poll() is None for node in nodes)
    return [status(node) for node in nodes]


def write(path, record):
    temporary = path.with_suffix(path.suffix + '.tmp')
    temporary.write_text(json.dumps(record, indent=2) + '\n')
    temporary.replace(path)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def run(archive, expected_digest, evidence, nodes, relays, record):
    archive_digest = digest(archive)
    if archive_digest != expected_digest:
        raise ValueError("Candidate archive SHA-256 does not match the verified digest")
    binary = evidence / 'qbtc-node'
    prefix = archive.stem
    with tarfile.open(archive, 'r:') as packed:
        with packed.extractfile(f'{prefix}/qbtc-node') as executable, binary.open('xb') as output:
            shutil.copyfileobj(executable, output)
        with packed.extractfile(f'{prefix}/BUILD-INFO.json') as source:
            build = json.load(source)
        with packed.extractfile(f'{prefix}/genesis/testdata/devnet-v2.json') as source:
            parameters = json.load(source)
    binary.chmod(0o700)

    def node_cmd(*args):
        run = subprocess.run([str(binary), *map(str, args)], capture_output=True, timeout=40)
        if run.returncode:
            raise RuntimeError(f'{args[0]} exited {run.returncode}: {run.stderr.decode(errors="replace")[:1200]}')
        return run.stdout

    def node_json(*args):
        return json.loads(node_cmd(*args))

    candidate = node_json('version')
    assert candidate == {name: build[name] for name in ('version', 'revision')}
    assert parameters['protocol_version'] == 2
    manifest = evidence / 'manifest.json'
    wallet = evidence / 'sender.key'
    sender = node_json('wallet-init', '--wallet', wallet)['owner_id']
    recipient = node_json('wallet-init', '--wallet', evidence / 'recipient.key')['owner_id']
    parameters['allocations'] = [{'amount': str(100 * QBTC), 'condition_type': 1, 'owner_id': sender}]
    parameters['genesis_time'] = datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    parameters['validators'] = []
    with contextlib.ExitStack() as reserved:
        for i in range(4):
            home = evidence / f'validator-{i + 1}'
            identity = node_json('validator-init', '--home', home)
            parameters['validators'].append(identity['validator'])
            ports = []
            for _ in range(2):
                sock = reserved.enter_context(socket.socket())
                sock.bind(('127.0.0.1', 0))
                ports.append(sock.getsockname()[1])
            nodes.append({'home': home, 'id': identity['node_id'], 'rpc': f'http://127.0.0.1:{ports[0]}', 'p2p': ports[1]})
        parameters['validators'].sort(key=lambda v: v['public_key'])
        write(manifest, parameters)
        genesis_bytes = node_cmd('genesis', '--manifest', manifest)
        chain_id = json.loads(genesis_bytes)['chain_id']
        for i in range(4):
            for j in range(4):
                if i != j:
                    relays[i, j] = Relay(('127.0.0.1', nodes[j]['p2p']))
    for i, node in enumerate(nodes):
        (node['home'] / 'config/genesis.json').write_bytes(genesis_bytes)
        peers = ','.join(f'{nodes[j]["id"]}@127.0.0.1:{relays[i,j].server_address[1]}' for j in range(4) if i != j)
        command = [str(binary), 'start', '--validator', '--home', str(node['home']), '--allow-duplicate-ip',
                   '--rpc-listen', node['rpc'].removeprefix('http://'), '--p2p-listen', f'127.0.0.1:{node["p2p"]}', '--peers', peers]
        with (node['home'] / 'node.log').open('wb') as log:
            node['process'] = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)
    record.update({'candidate': candidate, 'archive_sha256': archive_digest, 'chain_id': chain_id,
                   'manifest_sha256': digest(manifest), 'nodes': [{k: node[k] for k in ('id', 'rpc', 'p2p')} for node in nodes]})
    pids = [node['process'].pid for node in nodes]

    def topology(groups):
        assert all(node['process'].poll() is None for node in nodes)
        actual = [{p['node_info']['id'] for p in rpc(node, 'net_info')['peers']} for node in nodes]
        expected = [{nodes[j]['id'] for j in group if i != j} for i in range(4) for group in groups if i in group]
        return [sorted(peers) for peers in actual] if actual == expected else None

    def partition(groups):
        for (i, j), relay in relays.items():
            relay.allow(any(i in group and j in group for group in groups))
        return wait(f'peer topology {groups}', lambda: topology(groups))

    def at_least(target, selected=nodes):
        return all(n['height'] >= target and not n['catching_up'] for n in statuses(selected))

    def verify(node, height, owner=None, transport=None):
        args = ['verify', '--manifest', manifest, '--rpc', node['rpc'], '--height', height]
        if owner:
            args += ['--owner-id', owner]
        if transport:
            args += ['--tx-hash', transport]
        result = node_json(*args)
        assert result['chain_id'] == chain_id and result['execution_height'] == height
        return result

    def send(node, spent, amount, fee, case):
        original = f'{spent["tx_id"]}:{spent["index"]}'
        result = node_json('send', '--manifest', manifest, '--rpc', node['rpc'], '--wallet', wallet,
                           '--input', original, '--to', recipient, '--amount', amount, '--fee', fee)
        write(evidence / f'{case}-submission.json', result)
        return result

    def indexed(node, transport):
        try:
            result = rpc(node, 'tx', hash='0x' + transport, prove='false')
        except RPCError as error:
            detail = str(error.args[0]).lower()
            if 'not found' in detail:
                return None
            raise
        assert result['hash'].lower() == transport and int(result['tx_result']['code']) == 0
        return int(result['height'])

    def confirms(node, submission, height, spent, amount, fee):
        transport = submission['transaction_hash']
        paid = verify(node, height, recipient, transport)
        change = verify(node, height, sender, transport)
        before = verify(node, height - 1, sender)
        assert spent in before['unspent_outputs'] and spent not in change['unspent_outputs']
        assert int(paid['burned_fees']) - int(before['burned_fees']) == fee
        assert paid['transaction_id'] == change['transaction_id'] == submission['transaction_id']
        out = [utxo for utxo in paid['unspent_outputs'] if utxo['tx_id'] == submission['transaction_id']]
        assert len(out) == 1 and out[0]['amount'] == str(amount) and out[0]['index'] == 0
        assert len(change['unspent_outputs']) == 1
        new = change['unspent_outputs'][0]
        assert new['tx_id'] == submission['transaction_id'] and new['index'] == 1
        assert int(new['amount']) == int(spent['amount']) - amount - fee
        return paid, new

    def four_way(height, transfer):
        transport = transfer['transaction_hash']
        wait(f'four nodes reach signed successor at {height + 1}', lambda: at_least(height + 1))
        receipts = [
            {'recipient': verify(node, height, recipient, transport), 'sender': verify(node, height, sender, transport)}
            for node in nodes
        ]
        assert all(receipt == receipts[0] for receipt in receipts)
        return receipts

    whole = ([0, 1, 2, 3],)
    record['initial_topology'] = partition(whole)
    wait('healthy baseline', lambda: at_least(7))
    initial = statuses(nodes)
    funding = verify(nodes[0], 1, sender)['unspent_outputs']
    assert len(funding) == 1 and int(funding[0]['amount']) == 100 * QBTC
    record['initial_status'] = initial
    expected_majority = ([0, 1, 2], [3])
    record['three_one_topology'] = partition(expected_majority)
    time.sleep(DRAIN_SECONDS)
    minority_start = status(nodes[3])['height']
    minority_checkpoint = verify(nodes[3], minority_start - 1)
    majority_before = status(nodes[0])['height']
    majority_amount, majority_fee = QBTC, QBTC // 1000
    first = send(nodes[0], funding[0], majority_amount, majority_fee, 'three-one')
    h1 = wait('majority confirms partition transfer', lambda: indexed(nodes[0], first['transaction_hash']), seconds=60)
    assert h1 > majority_before and h1 > minority_start
    wait('majority signs successor', lambda: at_least(h1 + 1, nodes[:3]), seconds=60)
    paid1, change = confirms(nodes[0], first, h1, funding[0], majority_amount, majority_fee)
    assert topology(expected_majority) and status(nodes[3])['height'] == minority_start
    assert indexed(nodes[3], first['transaction_hash']) is None
    majority_commit = rpc(nodes[0], 'commit', height=h1)
    assert majority_commit['signed_header']['commit']['block_id']['hash'].lower() == paid1['block_hash']
    write(evidence / 'three-one-commit.json', majority_commit)
    signed = {sig['validator_address'] for sig in majority_commit['signed_header']['commit']['signatures']
              if int(sig['block_id_flag']) == 2}
    assert signed == {n['validator_address'] for n in initial[:3]}
    partition(whole)
    record['three_one'] = {'transfer_height': h1, 'minority_height': minority_start, 'commit_signers': sorted(signed),
                           'minority_checkpoint': minority_checkpoint, 'app_hash': paid1['app_hash'],
                           'recovered_receipts': four_way(h1, first)}
    write(evidence / 'partial.json', record)
    print(f'3:1 PASS: majority confirmed transfer at {h1}; isolated height {minority_start}; four-node convergence verified.', flush=True)

    expected_even = ([0, 1], [2, 3])
    record['two_two_topology'] = partition(expected_even)
    time.sleep(DRAIN_SECONDS)
    stopped = statuses(nodes)
    frozen = [item['height'] for item in stopped]
    assert min(frozen) > h1
    record['two_two_baselines'] = [verify(node, height - 1) for node, height in zip(nodes, frozen)]
    even_amount, even_fee = 1, QBTC // 500
    second = send(nodes[0], change, even_amount, even_fee, 'two-two')
    transport = second['transaction_hash']
    pending_hashes = [hashlib.sha256(base64.b64decode(tx)).hexdigest()
                      for tx in rpc(nodes[0], 'unconfirmed_txs').get('txs') or []]
    assert transport in pending_hashes
    samples = []
    start = time.monotonic()
    with (evidence / 'two-two-observations.jsonl').open('w') as output:
        while True:
            raw = statuses(nodes)
            connected = topology(expected_even)
            indexed_heights = [indexed(node, transport) for node in nodes]
            heights = [s['height'] for s in raw]
            sample = {'elapsed_seconds': round(time.monotonic() - start, 3), 'heights': heights,
                      'peers': connected, 'indexed_heights': indexed_heights, 'pids': [s['pid'] for s in raw]}
            output.write(json.dumps(sample) + '\n')
            output.flush()
            assert heights == frozen and connected and sample['pids'] == pids and all(h is None for h in indexed_heights)
            samples.append(sample)
            if sample['elapsed_seconds'] >= OBSERVE_SECONDS:
                break
            time.sleep(0.8)
    print(f'2:2 stall verified for {samples[-1]["elapsed_seconds"]:.1f}s at {frozen}; healing the partition.', flush=True)
    heal_started = time.monotonic()
    partition(whole)
    h2 = wait('quorum confirms pending transfer', lambda: indexed(nodes[0], transport), seconds=150)
    assert h2 > max(frozen)
    receipts = four_way(h2, second)
    paid2, ending_change = confirms(nodes[0], second, h2, change, even_amount, even_fee)
    assert int(paid2['burned_fees']) == majority_fee + even_fee
    assert len(paid2['unspent_outputs']) == 2
    assert sum(int(out['amount']) for out in paid2['unspent_outputs']) + int(ending_change['amount']) + int(paid2['burned_fees']) == 100 * QBTC
    assert [s['pid'] for s in statuses(nodes)] == pids
    record['two_two'] = {'stalled_heights': frozen, 'observation_seconds': samples[-1]['elapsed_seconds'], 'samples': len(samples),
                         'pending_transport_hash': transport, 'transfer_height_after_healing': h2,
                         'heal_and_verify_seconds': round(time.monotonic() - heal_started, 3), 'app_hash': paid2['app_hash'],
                         'total_burned_fees_atomic': paid2['burned_fees'], 'recovered_receipts': receipts}
    record['same_processes_across_partitions'] = True
    record['status'] = 'PASS'


def interrupt(*_):
    raise InterruptedError('received a termination signal')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--archive', required=True, type=Path, help='verified native wire v2 node archive')
    parser.add_argument('--sha256', required=True, help='independently verified SHA-256 of the archive')
    parser.add_argument('--workspace', required=True, type=Path, help='private output parent directory')
    args = parser.parse_args()
    if not __debug__:
        parser.error('run without Python optimization so verification assertions remain enabled')
    if not re.fullmatch(r'[a-f0-9]{64}', args.sha256):
        parser.error('--sha256 must be a lowercase SHA-256 digest')
    os.umask(0o077)
    signal.signal(signal.SIGTERM, interrupt)
    evidence = Path(tempfile.mkdtemp(prefix='partition-', dir=args.workspace.resolve()))
    print(f'PARTITION_RUN_DIR={evidence}', flush=True)
    record = {'status': 'FAIL', 'scope': 'Disposable loopback-only four-validator network using explicit TCP relays',
              'drain_seconds': DRAIN_SECONDS, 'observation_target_seconds': OBSERVE_SECONDS}
    nodes, relays = [], {}
    try:
        run(args.archive.resolve(), args.sha256, evidence, nodes, relays, record)
    except Exception as error:
        record['error'] = f'{type(error).__name__}: {error}'
        raise
    finally:
        for node in nodes:
            process = node.get('process')
            if process and process.poll() is None:
                process.terminate()
        for node in nodes:
            process = node.get('process')
            if process:
                try:
                    process.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=10)
        for relay in relays.values():
            relay.allow(False)
            relay.server_close()
        record['disposable_node_exit_codes'] = [node['process'].returncode for node in nodes if 'process' in node]
        if record['status'] == 'PASS' and record['disposable_node_exit_codes'] != [0] * 4:
            record['status'] = 'FAIL'
            record['error'] = 'A fixture validator failed to shut down cleanly'
        write(evidence / 'result.json', record)
    if record['status'] != 'PASS':
        raise RuntimeError(record['error'])
    print(f'PASS: {evidence / "result.json"}', flush=True)


if __name__ == '__main__':
    main()
