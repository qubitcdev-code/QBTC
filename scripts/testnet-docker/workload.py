"""Schedule and measure transfers on the local four-validator Docker fixture."""

import base64
from collections import Counter, defaultdict, deque
from datetime import datetime, timezone
import hashlib
import json
import math
import subprocess
import time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


FULL = (1800, (360, 720, 1080, 1440))
QUICK = (100, (12, 32, 52, 72))
STEADY_INTERVAL = 2
BURST_INTERVAL = 30
DOWNTIME = 12
SAMPLE_INTERVAL = 5
POLL_INTERVAL = 0.4


def utc():
    return datetime.now(timezone.utc).isoformat()


def save(path, value):
    temp = path.with_suffix('.tmp')
    temp.write_text(json.dumps(value, indent=2) + '\n')
    temp.replace(path)


def append(stream, value):
    stream.write(json.dumps(value, separators=(',', ':')) + '\n')
    stream.flush()


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def run(args, *, timeout=180, **kwargs):
    run = subprocess.run(list(map(str, args)), capture_output=True, timeout=timeout, **kwargs)
    if run.returncode:
        raise RuntimeError(f'{args[:2]} exited {run.returncode}: {run.stderr.decode(errors="replace")[:2000]}')
    return run.stdout


def rpc(node, method, *, post=False, **parameters):
    url = node['rpc'] + ('/' + method if not post else '')
    if post:
        input = json.dumps({'jsonrpc': '2.0', 'id': 'qbtc-load', 'method': method, 'params': parameters}).encode()
        request = Request(url, data=input, headers={'Content-Type':'application/json'})
    else:
        request = Request(url + ('?' + urlencode(parameters) if parameters else ''))
    try:
        with urlopen(request, timeout=3) as reply:
            response = json.load(reply)
    except HTTPError as error:
        with error:
            response = json.load(error)
        if 'error' not in response:
            raise
    if 'error' in response:
        raise RuntimeError(f'{method}: {response["error"]}')
    return response['result']


def status(node, chain_id):
    result = rpc(node, 'status')
    assert result['node_info']['id'] == node['id'] and result['node_info']['network'] == chain_id
    info = result['sync_info']
    height = int(info['latest_block_height'])
    if height > 0:
        assert int(result['validator_info']['voting_power']) == 1
    return height, info['catching_up']


def synced(node, chain_id, height):
    try:
        current, catching_up = status(node, chain_id)
    except OSError:
        return False
    return current >= height and not catching_up


def run_workload(nodes, lanes, out, chain_id, records, schedule, *,
                 start_process, sample_resources, read_log_sizes):
    duration, restart_times = schedule
    pending = {}
    lane_waiting = set()
    confirmed = []
    opportunities = deque()
    restarts = []
    cursor = 0
    tip_scanned = min(records['baseline_heights'])
    max_heights = {node['name']:0 for node in nodes}
    last_tip_change = time.monotonic()
    log_baseline = read_log_sizes(nodes)
    started = time.monotonic()
    records['load_start_utc'] = utc()
    records['settings'] = {'seconds':duration,'steady_interval_seconds':STEADY_INTERVAL,'burst_interval_seconds':BURST_INTERVAL,
                           'extra_transfers_per_burst':2,'max_in_flight':len(lanes),'node_offline_seconds':DOWNTIME,
                           'restart_seconds':restart_times,'poll_interval_seconds':POLL_INTERVAL,'sampling_seconds':SAMPLE_INTERVAL}
    save(out / 'running.json', records)
    print(f'{duration}-second workload started {records["load_start_utc"]}; baseline heights {records["baseline_heights"]}.', flush=True)
    next_steady, next_burst, next_sample, next_status = 0, BURST_INTERVAL, 0, min(duration, 300)
    recovering = None
    with (out/'transactions.jsonl').open('w') as tx_log, (out/'resources.jsonl').open('w') as resource_log, (out/'restarts.jsonl').open('w') as restart_log:
        while True:
            now = time.monotonic()
            elapsed = now - started
            if elapsed >= duration and not pending and len(restarts) == 4:
                break
            if elapsed > duration + 150:
                raise TimeoutError('workload did not drain or all nodes did not recover')
            if recovering is None and len(restarts) < 4 and elapsed >= restart_times[len(restarts)]:
                node = nodes[len(restarts)]
                assert all(peer['active'] and peer['process'].poll() is None for peer in nodes)
                recovering = {'node':node,'old_pid':node['process'].pid,'height_before':status(node,chain_id)[0]}
                node['active'] = False
                node['process'].terminate()
                recovering['stop'] = time.monotonic() - started
                recovering['height_at_stop'] = max(status(peer, chain_id)[0] for peer in nodes if peer['active'])
                append(restart_log, {'event':'stopped','node':node['name'],
                                     'elapsed_seconds':round(recovering['stop'],3),'pid':recovering['old_pid'],
                                     'height_at_stop':recovering['height_at_stop']})
            if recovering:
                node = recovering['node']
                if 'start' not in recovering and elapsed >= recovering['stop'] + DOWNTIME:
                    assert node['process'].poll() == 0, f'{node["name"]} failed to stop cleanly'
                    recovering['restart_height'] = max(status(peer, chain_id)[0] for peer in nodes if peer['active'])
                    recovering['start'] = time.monotonic() - started
                    start_process(node)
                    node['active'] = False
                    append(restart_log, {'event':'restarting','node':node['name'],
                                         'elapsed_seconds':round(recovering['start'],3),'pid':node['process'].pid})
                if 'start' in recovering and synced(node, chain_id, recovering['restart_height']):
                    elapsed = time.monotonic() - started
                    node['active'] = True
                    height, _ = status(node, chain_id)
                    event = {'event':'recovered','node':node['name'],'elapsed_seconds':round(elapsed,3),'old_pid':recovering['old_pid'],
                             'new_pid':node['process'].pid,'height_before':recovering['height_before'],'height_after':height,
                             'height_at_stop':recovering['height_at_stop'],'restart_height':recovering['restart_height'],
                             'stopped_at':round(recovering['stop'],4),'start_requested_at':round(recovering['start'],4),
                             'offline_seconds':round(recovering['start']-recovering['stop'],3),
                             'catch_up_seconds':round(elapsed-recovering['start'],3)}
                    restarts.append(event)
                    append(restart_log, event)
                    recovering = None
                    print(f'{event["node"]} restarted and caught up to height {height} at {elapsed:.1f}s.',flush=True)
                elif 'start' in recovering and elapsed > recovering['start'] + 120:
                    raise TimeoutError(f'{node["name"]} did not catch up')
            online = [node for node in nodes if node['active']]
            assert len(online) >= 3 and all(node['process'].poll() is None for node in online)
            state = [(node,status(node,chain_id)[0]) for node in online]
            for node,height in state:
                max_heights[node['name']] = max(max_heights[node['name']],height)
            reference, highest = max(state,key=lambda item:item[1])
            if highest > tip_scanned:
                last_tip_change = time.monotonic()
            if time.monotonic() - last_tip_change > 50:
                raise TimeoutError('no progress despite three online voting validators')
            for height in range(tip_scanned+1,highest+1):
                block = rpc(reference,'block',height=height)['block']
                for transport in [hashlib.sha256(base64.b64decode(tx)).hexdigest() for tx in block['data'].get('txs') or []]:
                    tx = pending.get(transport)
                    if tx is None or tx.get('height') is not None:
                        raise RuntimeError(f'unplanned or duplicate transaction {transport} at {height}')
                    tx.update({'height':height,'included_at':time.monotonic()-started})
                tip_scanned = height
            for transport,tx in list(pending.items()):
                if tx.get('height',highest) < highest:
                    result = rpc(reference,'tx',hash='0x'+transport,prove='false')
                    assert result['hash'].lower()==transport and int(result['height'])==tx['height'] and int(result['tx_result']['code'])==0
                    end = time.monotonic()-started
                    record = {**tx,'event':'confirmed','confirmed_at':round(end,4),
                              'inclusion_seconds':round(tx['included_at']-tx['submitted_at'],4),
                              'confirmation_seconds':round(end-tx['submitted_at'],4)}
                    append(tx_log,record)
                    confirmed.append(record)
                    lane_waiting.remove(tx['lane'])
                    del pending[transport]
                elif elapsed - tx['submitted_at'] > 90:
                    raise TimeoutError(f'a transaction was pending for more than 90 seconds: {transport}')
            if elapsed < duration:
                while next_steady <= elapsed:
                    opportunities.append('steady')
                    next_steady += STEADY_INTERVAL
                while next_burst <= elapsed:
                    opportunities.extend(('burst','burst'))
                    next_burst += BURST_INTERVAL
                while opportunities and time.monotonic()-started < duration:
                    available = [(cursor + offset) % len(lanes) for offset in range(len(lanes))
                                 if (cursor + offset) % len(lanes) not in lane_waiting]
                    if not available:
                        break
                    lane = available[0]
                    cursor = (lane + 1) % len(lanes)
                    planned = lanes[lane].popleft()
                    planned['amount'] = int(planned['amount'])
                    planned['fee'] = int(planned['fee'])
                    recipient_node = online[(len(confirmed) + len(pending)) % len(online)]
                    raw = planned.pop('raw')
                    tx = dict(planned,lane=lane,mode=opportunities.popleft(),publisher=recipient_node['name'],submitted_at=time.monotonic()-started)
                    transport = tx['hash']
                    assert transport not in pending and hashlib.sha256(base64.b64decode(raw)).hexdigest()==transport
                    accepted = rpc(recipient_node,'broadcast_tx_sync',post=True,tx=raw)
                    assert int(accepted['code'])==0 and accepted['hash'].lower()==transport, accepted
                    tx['accepted_at'] = round(time.monotonic()-started,4)
                    append(tx_log,{**tx,'event':'accepted'})
                    pending[transport] = tx
                    lane_waiting.add(lane)
            if elapsed >= next_sample:
                sample_resources(nodes,resource_log,elapsed)
                next_sample += SAMPLE_INTERVAL
            if elapsed >= next_status:
                print(f'{elapsed/60:.0f} min: {len(confirmed)} confirmed; {len(pending)} in flight; heights {list(max_heights.values())}.',flush=True)
                next_status += 300
            time.sleep(POLL_INTERVAL)
    assert time.monotonic()-started >= duration and len(restarts)==4
    expected = math.ceil(duration/STEADY_INTERVAL) + 2*math.floor((duration-1)/BURST_INTERVAL)
    assert len(confirmed) == expected and len({tx['hash'] for tx in confirmed}) == expected and not opportunities
    records['log_growth_bytes'] = {name: size - log_baseline[name] for name, size in read_log_sizes(nodes).items()}
    records.update({'completed_duration_seconds':round(time.monotonic()-started,3),'load_end_utc':utc(),
                    'restarts':restarts,'missed_scheduled_slots':len(opportunities),'last_scanned_height':tip_scanned})
    return confirmed


def nearest(values, rank):
    ordered = sorted(values)
    return ordered[math.ceil(len(ordered)*rank)-1]


def summarize(out, records, confirmed, schedule):
    def stats(values):
        return {'p50':nearest(values,.50),'p95':nearest(values,.95),'p99':nearest(values,.99),'maximum':max(values)}
    records['confirmed_transfers'] = len(confirmed)
    records['confirmation_latency_seconds'] = stats([tx['confirmation_seconds'] for tx in confirmed])
    records['inclusion_latency_seconds'] = stats([tx['inclusion_seconds'] for tx in confirmed])
    records['workload_mode_counts'] = Counter(tx['mode'] for tx in confirmed)
    records['fee_counts_atomic'] = Counter(tx['fee'] for tx in confirmed)
    records['latency_definition'] = 'Monotonic elapsed time from beginning of broadcast to local observation of the committed successor, including RPC and polling delay.'
    resources = defaultdict(list)
    for line in (out/'resources.jsonl').read_text().splitlines():
        for process in json.loads(line)['processes']:
            resources[process['name']].append(process)
    records['resource_usage'] = {name:{'samples':len(rows),'rss_kib':stats([p['rss_kib'] for p in rows]),
                                     'ps_percent_cpu':stats([p['ps_percent_cpu'] for p in rows])} for name,rows in resources.items()}
    minimum_samples = 340 if schedule == FULL else 12
    assert len(resources)==4 and all(x['samples'] >= minimum_samples for x in records['resource_usage'].values())
