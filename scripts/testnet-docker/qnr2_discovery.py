"""Cross-check historical and live pages against an independent spend plan."""

from datetime import timedelta
import json
import os
import re
import subprocess

from check_qnr2_concurrent import transaction
from check_qnr2_live import digest, rows, utc
from qnr2_live import require


def qbtc(value):
    whole, fraction = divmod(value, 10**18)
    return f"{whole}.{fraction:018}".rstrip("0").rstrip(".")


def verify_pages(page, checkpoint, owner, expected, live=False):
    """Read in page order. The fixture only creates one output per body."""
    total = sum(item[1] for item in expected)
    pages = 0
    ordered = sorted(expected)
    for offset in range(0, max(1, len(ordered)), 16):
        req = dict(method="discover", owner=owner, min_height=str(checkpoint["height"]))
        if live:
            req.update(method="discover_live", at_successor=checkpoint["successor"])
        if offset:
            req["cursor"] = cursor
        got = page(req)
        require(got["chain"] == checkpoint["chain_id"] and got["height"] == str(checkpoint["height"]) and
                got["app_hash"] == checkpoint["app_hash"] and got["results_hash"] == checkpoint["results_hash"],
                "different discovery checkpoint")
        if "successor" in checkpoint:
            require(got["successor"] == checkpoint["successor"] and got["signed_at"] == checkpoint["signed_at"],
                    "different signed successor")
        if live:
            fields = ("expires_at", "base_height", "base_snapshot_sha256")
            require(got["historical"] is False and "snapshot_sha256" not in got and
                    all(got[k] == checkpoint[k] for k in fields), "different live page")
        else:
            require(got["historical"] is True and got["snapshot_sha256"] == checkpoint["sha256"],
                    "different historical page")
        require(got["owner"] == owner and got["offset"] == offset and got["total_outputs"] == len(ordered) and
                got["total_atoms"] == str(total) and got["total_qbtc"] == qbtc(total), "wrong owner totals")
        coins = [dict(point=point, owner=owner, atoms=str(n), qbtc=qbtc(n), present=True, first_height=str(h))
                 for point, n, h in ordered[offset:offset+16]]
        require(got["coins"] == coins, "missing, duplicate, reordered or changed output")
        if offset + 16 < len(ordered):
            cursor = got.get("next_cursor")
            require(isinstance(cursor, str) and re.fullmatch("[0-9a-f]{80}", cursor), "missing next page")
        else:
            require("next_cursor" not in got, "unexpected trailing page")
        pages += 1
    return dict(pages=pages, outputs=len(ordered), atoms=str(total))


def plan(manifest, receipts, height):
    stride = 1952 + 8 + 32
    starts = [44 + i * stride + 1952 + 8 for i in range(4)]
    owners = [manifest[k:k+32] for k in starts]
    net = digest(b"network", manifest)
    require(len(receipts) == 50 and {r["Index"] for r in receipts} == set(range(50)), "wrong receipt set")
    result = {o.hex(): [] for o in owners}
    for r in receipts:
        i = r["Index"]
        _, body, slot, amount, fee = transaction(i, 50, net, owners)
        if r["Height"] <= height:
            item = digest(b"tx", body).hex() + ":0", amount - fee, r["Height"]
        else:
            slot = 0
            item = digest(b"grant", net + i.to_bytes(4, "little")).hex() + ":0", amount, 1
        result[owners[slot].hex()].append(item)
    return result


def wallet_reader(tag, common, files, manifest, pin, follow=False):
    """Reopen one wallet per page. Only the live wallet sees the observer."""
    client = files.parent / ("follow-client" if follow else "client")
    client.mkdir(mode=0o700)
    (files / "manifest.bin").write_bytes(manifest)
    prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
    network = ["--network", tag] if follow else ["--network=none"]
    observer = "172.29.209.14:28665" if follow else "127.0.0.1:28665"

    def query(name, row, request, success=True):
        cmd = [*prefix, "docker", "--host", "unix:///var/run/docker.sock", "run", "--rm", "-i", *common,
               *network, "-v", f"{files}:/public:ro", "-v", f"{client}:/client", tag,
               "/wallet", "--experimental", "--rpc", observer, "--manifest", "/public/manifest.bin",
               "--pin", pin, "--state", "/client/db", "--snapshot", "/public/" + name,
               "--snapshot-pin", row["sha256"]]
        if follow:
            cmd.append("--follow")
        if not (client / "db").exists():
            cmd.append("--init")
        p = subprocess.run(cmd, text=True, capture_output=True, input=json.dumps(request), timeout=60)
        if success:
            require(p.returncode == 0, f"wallet {name} failed: {p.stderr.strip()}")
            return json.loads(p.stdout)
        require(p.returncode == 1 and not p.stdout and "stale" in p.stderr.lower(), "expected stale checkpoint")
        return None
    return query


def follow_anchor(first, base, height):
    require(first["chain"] == base["chain_id"] and int(first["height"]) >= height > base["height"] and
            first["historical"] is False and first["base_height"] == str(base["height"]) and
            first["base_snapshot_sha256"] == base["sha256"], "wrong replay base or height")
    require(all(re.fullmatch("[0-9a-f]{64}", first[k]) for k in ("app_hash", "results_hash", "successor")),
            "invalid live identifiers")
    require(utc(first["expires_at"]) - utc(first["signed_at"]) == timedelta(seconds=60), "wrong live expiry")
    fields = ("app_hash", "results_hash", "successor", "signed_at", "expires_at", "base_height", "base_snapshot_sha256")
    return dict(chain_id=first["chain"], height=int(first["height"]), **{k: first[k] for k in fields})


def follow_discovery(tag, common, files, out, manifest, pin, base, height):
    query = wallet_reader(tag, common, files, manifest, pin, follow=True)
    first = query("base", base, dict(method="discover_live", owner="0"*64, min_height=str(height)))
    anchor = follow_anchor(first, base, height)
    probe = verify_pages(lambda req: first, anchor, "0"*64, [], live=True)
    expected = plan(manifest, list(rows(out / "transactions.jsonl")), anchor["height"])
    pages = {owner: verify_pages(lambda req: query("base", base, req), anchor, owner, values, live=True)
             for owner, values in expected.items()}
    return dict(**anchor, empty_owner=probe, owners=pages)


def discovery(tag, common, files, out, manifest, summary):
    """Run one offline wallet command per page and reopen the same checkpoint."""
    query = wallet_reader(tag, common, files, manifest, summary["manifest_sha256"])
    receipts = list(rows(out / "transactions.jsonl"))
    pages = {}

    for name in ("base", "middle", "latest"):
        row = summary[name]
        expected = plan(manifest, receipts, row["height"])
        pages[name] = {owner: verify_pages(lambda req: query(name, row, req), row, owner, values)
                       for owner, values in expected.items()}
    # The offline observer export carries the canonical embedded commit.
    # Its votes can differ from a live RPC commit for the very same header.
    # Match the signed header identity, timestamp, both roots and all pages.
    follow = summary["follow"]
    row = dict(follow["observer"], successor=follow["successor"], signed_at=follow["signed_at"])
    expected = plan(manifest, receipts, row["height"])
    pages["follow"] = {owner: verify_pages(lambda req: query("follow", row, req), row, owner, values)
                       for owner, values in expected.items()}
    require(pages["follow"] == follow["owners"], "live and historical owner totals disagree")
    empty = verify_pages(lambda req: query("follow", row, req), row, "0"*64, [])
    require(empty == follow["empty_owner"], "wrong empty address after observer export")
    query("base", summary["base"], dict(method="discover", owner=next(iter(expected))), success=False)
    return pages
