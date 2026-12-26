#!/usr/bin/env python3
"""Independently price and time a signed archive after qnr2-load verify."""
import argparse
import base64
from collections import Counter
from hashlib import sha256
import json
from pathlib import Path

from check_qnr2_live import GRANT, Ledger, WITNESS, digest, require, rows, summary


class StorageFlag(argparse.Action):
    """Require one unambiguous selection on every storage-aware CLI."""

    def __call__(self, parser, namespace, values, option_string=None):
        if getattr(namespace, self.dest):
            parser.error(f"duplicate option {option_string}")
        setattr(namespace, self.dest, True)


def storage_arguments(parser):
    for option, help_text in (
            ("--resident-index", "use a resident index on all five replicas and the live driver"),
            ("--packed-journal", "use packed journals on all five replicas, keeping the driver and replay plain"),
            ("--height-journal", "isolate packed rows by height, requires --resident-index and --packed-journal")):
        parser.add_argument(option, action=StorageFlag, nargs=0, default=False, help=help_text)


def valid_storage(resident, packed, height):
    return (all(type(flag) is bool for flag in (resident, packed, height)) and
            (not height or (resident and packed)))


def plain_replay(report):
    flags = ("resident_index", "packed_journal", "height_journal", "trim_observer_wal")
    return isinstance(report, dict) and all(key not in report for key in flags)


def unique(pairs):
    obj = dict(pairs)
    require(len(obj) == len(pairs), "duplicate JSON field")
    return obj


def transaction(index, count, net, owners):
    amount = GRANT // count + (GRANT % count if index == count - 1 else 0)
    slot = index % 3 + 1
    fee = 8 << (slot - 1)
    point = digest(b"grant", net + index.to_bytes(4, "little"))
    grant = b"\0" + amount.to_bytes(16, "little") + owners[0] + (1).to_bytes(8, "little")
    body = (b"QNR2\x02\0" + net + b"\x01\0" + point + bytes(4) + b"\x01\0" +
            (amount - fee).to_bytes(16, "little") + b"\x01" + owners[slot])
    return grant, body, slot, amount, fee


def timings(receipts, rate, seconds, elapsed):
    count = rate * seconds
    end = seconds * 1_000_000
    require(type(elapsed) is int and len(receipts) == count and end <= elapsed <= end + 180_000_000,
            "wrong duration")
    classes = {}
    slip = []
    confirmations = {}
    for i, row in enumerate(receipts):
        require(all(type(row[k]) is int for k in
                    ("Index", "Height", "Fee", "SentUS", "AckUS", "IncludedUS", "ConfirmedUS")),
                "invalid receipt field")
        sent, ack = row["SentUS"], row["AckUS"]
        due = i * 1_000_000 // rate
        require(row["Index"] == i and due <= sent <= ack <= elapsed,
                "invalid schedule")
        require(sent <= row["IncludedUS"] <= row["ConfirmedUS"] <= elapsed, "invalid receipt times")
        require(row["Status"] in ("admitted", "unknown"), "rejected or mismatched acknowledgement")
        slip.append((sent - due) / 1000)
        # One verified successor timestamps all spends at the preceding height.
        h = row["Height"]
        require(h > 1 and confirmations.setdefault(h, row["ConfirmedUS"]) == row["ConfirmedUS"],
                "inconsistent successor timestamp")
    previous = 0
    for h in sorted(confirmations):
        require(previous <= confirmations[h], "out-of-order confirmation")
        previous = confirmations[h]
    for fee in (8, 16, 32, None):
        group = [r for r in receipts if fee is None or r["Fee"] == fee]
        classes[str(fee or "all")] = {
            name: summary([(r[field] - r["SentUS"]) / 1000 for r in group])
            for name, field in (("inclusion_ms", "IncludedUS"), ("confirmation_ms", "ConfirmedUS"))
        }
    sent, included, confirmed = (sum(r[field] < end for r in receipts)
                                  for field in ("SentUS", "IncludedUS", "ConfirmedUS"))
    statuses = Counter(r["Status"] for r in receipts)
    return {"offered_tps": rate, "window_seconds": seconds, "sent_in_window": sent,
            "acknowledgements": {k: statuses[k] for k in ("admitted", "unknown", "rejected")},
            "schedule_slip_ms": summary(slip), "sent_after_window": count - sent,
            "included_in_window": included, "confirmed_in_window": confirmed,
            "not_included_at_end": sent - included, "awaiting_successor_at_end": included - confirmed,
            "confirmed_tps_in_window": round(confirmed / seconds, 3),
            "confirmed_tps_with_drain": round(count * 1_000_000 / elapsed, 3),
            "drain_seconds": (elapsed - end) / 1_000_000, "latency": classes}


def check(directory):
    def read(name):
        return json.loads((directory / name).read_text(), object_pairs_hook=unique)
    bench = read("benchmark.json")
    require("height_journal" not in bench, "height journals require a sustained workload")
    rate, seconds = bench["rate"], bench["seconds"]
    require(type(rate) is int and type(seconds) is int and rate in (10, 50, 100) and seconds in (5, 30),
            "unknown profile")
    n = rate * seconds
    receipts = list(rows(directory / "transactions.jsonl"))
    result = timings(receipts, rate, seconds, bench["elapsed_us"])

    def spend(row, net, owners):
        _, body, slot, amount, fee = transaction(row["Index"], n, net, owners)
        return body, 0, slot, amount, fee

    return reconcile(directory, receipts, n, spend, result)


def reconcile(directory, receipts, grants, spend, result, *, block_rows=rows):
    """Check an exact transfer plan in signed execution order."""
    n = len(receipts)
    report = json.loads((directory / "report.json").read_text(), object_pairs_hook=unique)
    require(plain_replay(report), "independent replay requires a plain journal and no replica storage flags")
    manifest = (directory / "manifest.bin").read_bytes()
    offset = 44 + 4 * (1952 + 8 + 32)
    require(len(manifest) == offset + 4 + grants * 57 and
            int.from_bytes(manifest[offset:offset+4], "little") == grants, "invalid grants")
    # The single-grant oracle uses the same initial per-owner totals.
    owner = manifest[44 + 1960:44 + 1992]
    ledger = Ledger(manifest[:offset] + (1).to_bytes(4, "little") + b"\0" +
                    GRANT.to_bytes(16, "little") + owner + (1).to_bytes(8, "little"))
    net = digest(b"network", manifest)
    require(report["chain"] == "qnr2-" + base64.urlsafe_b64encode(net).decode().rstrip("="), "wrong chain")
    for i in range(grants):
        j = offset + 4 + i * 57
        grant = transaction(i, grants, net, ledger.owners)[0]
        require(grant == manifest[j:j+57], "invalid grant allocation")
    pending = {r["Hash"]: r for r in receipts}
    require(len(pending) == n, "duplicate receipt")
    height = peak = verified = 0
    for height, raw in enumerate(block_rows(directory / "blocks.jsonl"), 1):
        block = raw["Block"]
        header = block["header"]
        require(int(header["height"]) == height and header["chain_id"] == report["chain"], "wrong block")
        flags = [v["block_id_flag"] for v in block["last_commit"]["signatures"] or []]
        require((height == 1 and not flags) or (height > 1 and len(flags) == 4 and flags.count(2) >= 3),
                "invalid quorum")
        total = 0
        txs = block["data"]["txs"] or []
        peak = max(peak, len(txs))
        observed = verified
        for encoded in txs:
            tx = base64.b64decode(encoded, validate=True)
            row = pending.pop(sha256(tx).hexdigest(), None)
            require(row is not None, "unknown or duplicate transfer")
            require(observed <= row["IncludedUS"], "out-of-order inclusion")
            observed = row["IncludedUS"]
            verified = row["ConfirmedUS"]
            body, source, slot, amount, fee = spend(row, net, ledger.owners)
            require(tx[:-WITNESS] == body and row["Fee"] == fee and
                    height == row["Height"], "unexpected spend")
            ledger.balances[source] -= amount
            ledger.balances[slot] += amount - fee
            ledger.charges += fee
            total += fee
        ledger.advance(header["time"], flags, total)
    require(not pending and report["height"] == height and report["transfers"] == n and
            report["claims"] == 0 and report["redeemed"] == ["0"] * 4, "incomplete delivery")
    require(report["balances"] == list(map(str, ledger.balances)) and
            report["subsidies"] == list(map(str, ledger.subsidies)) and
            report["fees"] == list(map(str, ledger.fees)), "allocation mismatch")
    subsidy = sum(ledger.subsidies)
    require(report["issued"] == list(map(str, [GRANT, 0, subsidy, 0, 0, 0])) and
            report["gross"] == str(GRANT + subsidy) and report["live"] == str(sum(ledger.balances)) and
            report["burned"] == str(ledger.burned) and report["unclaimed"] == str(subsidy + sum(ledger.fees))
            and ledger.charges == ledger.burned + sum(ledger.fees), "accounting mismatch")
    result.update(peak_block=peak, confirmed=n, fees=ledger.charges, burned=ledger.burned,
                  credits=sum(ledger.fees), app_hash=report["app_hash"], height=height)
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("directory", type=Path)
    print(json.dumps(check(parser.parse_args().directory), indent=2))
