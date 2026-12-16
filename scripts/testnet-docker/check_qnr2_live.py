#!/usr/bin/env python3
"""Check 30-minute QNR2 workload evidence after qnr2-load verify.

The Go verifier authenticates the signed history. This independent check
recomputes the expected workload and accounting from that history and checks
the host's timing, interruption and resource observations for consistency.
Host observations themselves are not signed by the validators.
"""

import argparse
import base64
from datetime import datetime, timezone
from hashlib import sha256
import json
import math
from pathlib import Path
import re
import statistics


GRANT = 100 * 10**18
SECURITY = 6_000_000 * 10**18
WITNESS = 1952 + 3309
# VM wall time can slew relative to the monotonic workload and RPC clocks.
# These limits apply only to comparisons across clocks, never to duration.
CLOCK_SKEW = 3
HANDOFF_SKEW = 0.25


def check_elapsed(started, loaded, finished, seconds):
    elapsed = finished["elapsed"]
    wall = finished["time"] - loaded
    require(seconds <= elapsed <= seconds + 360 and
            seconds <= finished["time"] - started <= seconds + 360 and
            abs(wall - elapsed) <= CLOCK_SKEW, "wrong workload duration")
    return wall - elapsed


def require(ok, message):
    if not ok:
        raise ValueError(message)


def rows(path):
    with path.open() as stream:
        for line in stream:
            yield json.loads(line)


def utc(value):
    # Go RFC3339Nano uses a variable number of fractional digits. Normalize
    # them to six digits for Python versions before 3.11.
    require(value.endswith("Z"), "expected UTC timestamp")
    date, _, fraction = value[:-1].partition(".")
    return datetime.fromisoformat(date + "." + (fraction + "000000")[:6] + "+00:00")


def timestamp(value):
    return utc(value).timestamp()


def digest(label, data):
    return sha256(b"QBTC/QNR2/" + label + b"\0" + data).digest()


def summary(values):
    """Use observed samples and nearest ranks without interpolation."""
    values = sorted(values)
    require(values, "no observations")
    return {"count": len(values), "mean": round(statistics.mean(values), 3),
            **{f"p{p}": values[math.ceil(len(values) * p / 100) - 1] for p in (50, 95, 99)},
            "max": values[-1]}


class Ledger:
    """Integer oracle for one rotating grant and unspent claim payouts."""

    def __init__(self, raw):
        size = 1952 + 8 + 32
        require(raw[:4] == b"QNR2" and len(raw) == 44 + size * 4 + 4 + 57, "unexpected manifest")
        self.network = digest(b"network", raw)
        self.chain = "qnr2-" + base64.urlsafe_b64encode(self.network).decode().rstrip("=")
        self.genesis = int.from_bytes(raw[36:44], "little")
        start = datetime.fromtimestamp(self.genesis, timezone.utc)
        try:
            end = start.replace(year=start.year + 100)
        except ValueError:
            end = start.replace(year=start.year + 100, day=28)
        self.duration = int((end - start).total_seconds())
        self.previous = 0
        self.keys, self.owners = [], []
        for i in range(4):
            slot = raw[44 + i * size:44 + (i + 1) * size]
            require(int.from_bytes(slot[1952:1960], "little") == 1, "non-unit voting power")
            self.keys.append(slot[:1952].hex())
            self.owners.append(slot[1960:])
        require(raw[-61:] == (1).to_bytes(4, "little") + b"\0" + GRANT.to_bytes(16, "little") +
                self.owners[0] + (1).to_bytes(8, "little"), "wrong genesis grant")
        self.point = digest(b"grant", self.network + bytes(4))
        self.value = GRANT
        self.balances = [GRANT, 0, 0, 0]
        self.fees = [0] * 4
        self.subsidies = [0] * 4
        self.redeemed = [0] * 4
        self.burned = self.charges = self.transfers = self.claims = 0

    def transaction(self, raw, seq, claim_target=None, claim_slot=None):
        if seq % 5 == 0:
            slot = self.claims % 4 if claim_slot is None else claim_slot
            require(len(raw) == 69 + WITNESS and raw[:37] == b"QRC2" + self.network + bytes([slot]),
                    f"claim order at transaction {seq}")
            old, target = (int.from_bytes(raw[j:j + 16], "little") for j in (37, 53))
            require(old == self.redeemed[slot] and target == claim_target and
                    old + 1 < target <= self.subsidies[slot] + self.fees[slot],
                    f"claim amount at transaction {seq}")
            self.balances[slot] += target - old - 1
            self.redeemed[slot] = target
            self.claims += 1
            self.burned += 1
            return 0

        src = self.transfers % 4
        dst = (src + 1) % 4
        fee = 8 * (1 + seq % 4)
        self.balances[src] -= self.value
        self.value -= fee
        self.balances[dst] += self.value
        body = (b"QNR2\x02\0" + self.network + b"\x01\0" + self.point + bytes(4) +
                b"\x01\0" + self.value.to_bytes(16, "little") + b"\x01" + self.owners[dst])
        require(len(raw) == len(body) + WITNESS and raw.startswith(body), f"transfer mismatch at {seq}")
        self.point = digest(b"tx", body)
        self.transfers += 1
        self.charges += fee
        return fee

    def advance(self, when, flags, fee):
        # Truncate fractional seconds before timestamp conversion to avoid
        # float rounding across a whole-second issuance boundary.
        now = int(utc(when).replace(microsecond=0).timestamp()) - self.genesis
        require(self.previous <= now < self.duration, "invalid local block time")
        low = max(self.previous, now - 10)
        delta = SECURITY * now // self.duration - SECURITY * low // self.duration
        self.previous = now
        self.burned += fee
        for slot, flag in enumerate(flags):
            if flag == 2:
                self.subsidies[slot] += delta // 4
                self.fees[slot] += fee // 8
                self.burned -= fee // 8

    def check(self, report):
        subsidy = sum(self.subsidies)
        expected = {"balances": self.balances, "subsidies": self.subsidies, "fees": self.fees,
                    "redeemed": self.redeemed, "issued": [GRANT, 0, subsidy, 0, 0, 0]}
        for field, values in expected.items():
            require(report[field] == list(map(str, values)), f"{field} mismatch")
        unclaimed = subsidy + sum(self.fees) - sum(self.redeemed)
        for field, value in {"gross": GRANT + subsidy, "burned": self.burned,
                             "live": sum(self.balances), "unclaimed": unclaimed}.items():
            require(report[field] == str(value), f"{field} mismatch")
        require(GRANT + subsidy == sum(self.balances) + unclaimed + self.burned, "conservation failure")
        require(report["transfers"] == self.transfers > 0 and report["claims"] == self.claims > 0,
                "transaction count mismatch")


def replay(directory, ledger, report, started, finished, seconds, retention=False):
    samples = list(rows(directory / "transactions.jsonl"))
    votes = {}
    previous = started
    confirmed_ns = 0
    overlap = 0
    seq = 0
    height = last_tx = 0
    claim_slot = claim_target = None
    for height, item in enumerate(rows(directory / "blocks.jsonl"), 1):
        block = item["Block"]
        header = block["header"]
        require(int(header["height"]) == height and header["chain_id"] == ledger.chain, "discontinuous history")
        flags = [sig["block_id_flag"] for sig in block["last_commit"]["signatures"] or []]
        require((height == 1 and not flags) or (height > 1 and len(flags) == 4 and flags.count(2) >= 3),
                "invalid embedded participation")
        votes[height - 1] = flags
        txs = block["data"]["txs"] or []
        require(len(txs) <= 1, "unexpected batch")
        fee = 0
        if txs:
            require(not last_tx or height > last_tx + 1, "submission before signed successor")
            last_tx = height
            require(seq < len(samples), "missing transaction timing")
            sample = samples[seq]
            seq += 1
            raw = base64.b64decode(txs[0], validate=True)
            kind = "claim" if seq % 5 == 0 else "transfer"
            require(sample["Height"] == height and sample["Kind"] == kind and
                    sample["Hash"] == sha256(raw).hexdigest(), f"receipt mismatch at {height}")
            sent = timestamp(sample["Submitted"])
            inclusion, confirmation = sample["InclusionMS"], sample["ConfirmationMS"]
            if retention:
                offset, current = sample.get("SentNS"), sample.get("ConfirmedNS")
                require(type(offset) is int and type(current) is int and
                        confirmed_ns <= offset <= current and offset <= (seconds+1) * 10**9 and
                        (current - offset) // 10**6 == confirmation and
                        abs(sent - started - offset / 10**9) <= CLOCK_SKEW,
                        f"invalid monotonic timing at {height}")
                confirmed_ns = current
            else:
                require(sent <= started + seconds + 1, "submission after workload deadline")
            overlap += max(0, previous - sent)
            require(0 <= inclusion <= confirmation <= 180000 and
                    previous - HANDOFF_SKEW <= sent <= previous + 90 and overlap <= CLOCK_SKEW,
                    f"timing mismatch at {height}")
            previous = sent + confirmation / 1000
            fee = ledger.transaction(raw, seq, claim_target, claim_slot)
            claim_target = None
        ledger.advance(header["time"], flags, fee)
        if height == last_tx + 1 and seq % 5 == 4:
            # Sign immediately after the previous operation's successor.
            # Empty blocks during a delayed inclusion do not change that target.
            slot = ledger.claims % 4
            if retention:
                for _ in range(4):
                    if ledger.subsidies[slot] + ledger.fees[slot] > ledger.redeemed[slot] + 1:
                        break
                    slot = (slot + 1) % 4
            claim_slot = slot
            claim_target = ledger.subsidies[slot] + ledger.fees[slot]
    require(height == last_tx == report["height"] and seq == len(samples), "extra samples or truncated replay")
    if retention:
        require(seconds * 10**9 <= confirmed_ns <= (seconds+180) * 10**9 and
                previous <= finished + CLOCK_SKEW, "incomplete monotonic client interval")
    else:
        require(started + seconds <= previous <= finished + 1, "incomplete client interval")
    ledger.check(report)
    return votes, {name: {metric: summary([s[metric] for s in samples if name in ("all", s["Kind"])])
                          for metric in ("InclusionMS", "ConfirmationMS")}
                   for name in ("all", "transfer", "claim")}


def resources(samples):
    require(len(samples) >= 2, "missing resource observations")
    usage = [[] for _ in range(5)]
    for sample in samples:
        require(len(sample["usage"]) == len(sample["log_bytes"]) == 5, "missing container statistics")
        seen = set()
        for line in sample["usage"]:
            name, cpu, memory, *_ = line.split()
            i = int(name.rsplit("-", 1)[1])
            require(0 <= i < 5 and i not in seen, "unexpected container statistics")
            seen.add(i)
            match = re.fullmatch(r"([0-9.]+)(B|KiB|MiB|GiB)", memory)
            require(match and cpu.endswith("%"), "unexpected Docker units")
            mib = float(match[1]) * 1024 ** (("B", "KiB", "MiB", "GiB").index(match[2]) - 2)
            rate = float(cpu[:-1])
            require(math.isfinite(rate) and rate >= 0 and mib > 0, "invalid CPU or memory observation")
            usage[i].append((rate, mib))

    output = []
    for i, metrics in enumerate(usage):
        logs = [s["log_bytes"][i] for s in samples]
        require(logs == sorted(logs) and logs[0] >= 0, "log counter reset")
        out = {"node": i, "cpu_percent": summary([x[0] for x in metrics]),
               "docker_mib": summary([x[1] for x in metrics]),
               "log_bytes": {"first": logs[0], "last": logs[-1], "growth": logs[-1] - logs[0]}}
        if any("rss_kib" in s for s in samples):
            rss = [s["rss_kib"][i] / 1024 for s in samples]
            require(min(rss) > 0, "invalid process RSS")
            out["rss_mib"] = summary(rss)
        output.append(out)
    return output


def interruptions(events, slots, votes, cuts, tx_heights, downtimes=None):
    outages = []
    minimum = 25 if events[0]["duration"] == 1800 else 10
    for node, offset in enumerate(cuts):
        if downtimes is not None:
            minimum = downtimes[node]
        stop, start, recovered = events[2 + node * 3:5 + node * 3]
        require(all(e["node"] == node for e in (stop, start, recovered)), "wrong restart order")
        require(offset - CLOCK_SKEW <= stop["time"] - events[1]["time"] <= offset + 30, "wrong restart interval")
        # The stop event precedes graceful shutdown. Allow 15 seconds
        # for Docker to stop the node and 15 more for polling and startup.
        interval = start["time"] - stop["time"]
        require(minimum <= interval <= minimum + 30, "invalid offline interval")
        require(min(stop["heights"]) > 0 and max(stop["heights"]) - min(stop["heights"]) <= 3,
                "lagging node before interruption")
        first, last = stop["heights"][4] + 1, start["heights"][4]
        require(start["heights"][node] == 0 and last >= first, "no progress while offline")
        heights = recovered["heights"]
        require(min(heights) > 0 and max(heights) - min(heights) <= 2 and heights[4] >= last,
                "incomplete catch-up")
        slot = slots[node]
        # A commit at H is embedded by the signed block at H+1.
        absent = [h for h in range(first, last + 1) if votes[h][slot] == 1]
        require(absent, "missing absent validator in signed history")
        next_stop = events[5 + node * 3]["heights"][4] if node + 1 < len(cuts) else max(votes)
        resumed = next((h for h in range(last + 1, next_stop + 1) if votes[h][slot] == 2), None)
        require(resumed is not None, "validator did not resume signing")
        included = sorted(tx_heights.intersection(absent))
        require(included, "no transfer or claim in the observed absence")
        outages.append({"node": node, "slot": slot, "absent_decisions": len(absent),
                        "stop_to_start_seconds": round(interval, 3),
                        "offline_transactions": len(included), "first_absent_height": absent[0],
                        "last_absent_height": absent[-1], "resumed_height": resumed,
                        "recovery_seconds": round(recovered["time"] - start["time"], 3)})
    return outages


def check(directory, seconds=1800, cuts=(240, 660, 1080, 1500), downtimes=None):
    ledger = Ledger((directory / "manifest.bin").read_bytes())
    report = json.loads((directory / "report.json").read_text())
    started = timestamp((directory / "started").read_text().strip())
    all_events = list(rows(directory / "events.jsonl"))
    samples = [e for e in all_events if e["kind"] == "stats"]
    events = [e for e in all_events if e["kind"] != "stats"]
    require([e["kind"] for e in events] == ["ready", "load"] + ["stop", "start", "recovered"] * len(cuts) +
            ["finished"] + ["replica"] * 5, "incomplete event sequence")
    require(all(a["time"] <= b["time"] for a, b in zip(all_events, all_events[1:])), "out-of-order events")
    ready, loaded, finished = events[0], events[1], events[-6]
    require(ready["duration"] == seconds and sorted(ready["validators"]) == sorted(ledger.keys),
            "wrong duration or validator set")
    slots = [ledger.keys.index(key) for key in ready["validators"]]
    require(ready["time"] <= started <= loaded["time"] <= started + 10, "invalid start time")
    drift = check_elapsed(started, loaded["time"], finished, seconds)
    # Four-node outage samples cannot include process RSS for a stopped replica.
    stops = [e["time"] for e in events if e["kind"] == "stop"]
    def gap_ok(a, b):
        interrupted = sum(seconds for stop, seconds in zip(stops, downtimes or ()) if a <= stop <= b)
        return 0 < b - a < 120 + interrupted

    require(len(samples) >= (seconds - sum(downtimes or ())) // 45 and samples[0]["time"] <= started and
            samples[-1]["time"] >= started + seconds - 5 and
            all(gap_ok(a["time"], b["time"]) for a, b in zip(samples, samples[1:])),
            "incomplete sampling interval")
    for i, event in enumerate(events[-5:]):
        match = re.fullmatch(r"durable=(\d+) verified=(\d+) root=([0-9a-f]{64})", event["result"])
        require(event["node"] == i and match and int(match[1]) >= int(match[2]) == report["height"]
                and match[3] == report["app_hash"], "durable replica disagreement")
    votes, latency = replay(directory, ledger, report, started, finished["time"], seconds, downtimes is not None)
    tx_heights = {s["Height"] for s in rows(directory / "transactions.jsonl")}
    outages = interruptions(events, slots, votes, cuts, tx_heights, downtimes)
    return {"duration_seconds": seconds, "wall_minus_monotonic_seconds": round(drift, 3), "host_elapsed_seconds": round(finished["elapsed"], 3),
            "height": report["height"], "app_hash": report["app_hash"], "results_hash": report["results_hash"],
            "transfer_fee_atoms": str(ledger.charges), "claim_fee_atoms": str(ledger.claims),
            "credited_fee_atoms": str(sum(ledger.fees)), "burned_atoms": str(ledger.burned),
            "latency": latency, "restarts": outages, "resources": resources(samples)}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    print(json.dumps(check(args.directory), sort_keys=True, indent=2))
