"""Cross-check every historical page against an independent spend plan."""

import json
import os
import re
import subprocess

from check_qnr2_concurrent import transaction
from check_qnr2_live import digest, rows
from qnr2_live import require


def qbtc(value):
    whole, fraction = divmod(value, 10**18)
    return f"{whole}.{fraction:018}".rstrip("0").rstrip(".")


def verify_pages(page, checkpoint, owner, expected):
    """Read in page order. The fixture only creates one output per body."""
    total = sum(item[1] for item in expected)
    pages = 0
    ordered = sorted(expected)
    for offset in range(0, max(1, len(ordered)), 16):
        req = dict(method="discover", owner=owner, min_height=str(checkpoint["height"]))
        if offset:
            req["cursor"] = cursor
        got = page(req)
        require(got["chain"] == checkpoint["chain_id"] and got["height"] == str(checkpoint["height"]) and
                got["app_hash"] == checkpoint["app_hash"] and got["results_hash"] == checkpoint["results_hash"]
                and got["snapshot_sha256"] == checkpoint["sha256"] and got["historical"] is True,
                "different discovery checkpoint")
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


def discovery(tag, common, files, out, manifest, summary):
    """Run one offline wallet command per page and reopen the same checkpoint."""
    client = files.parent / "client"
    client.mkdir(mode=0o700)
    (files / "manifest.bin").write_bytes(manifest)
    prefix = [] if os.geteuid() == 0 else ["sudo", "-n"]
    receipts = list(rows(out / "transactions.jsonl"))
    pages = {}

    def query(name, request, success=True):
        row = summary[name]
        cmd = [*prefix, "docker", "--host", "unix:///var/run/docker.sock", "run", "--rm", "-i", *common,
               "--network=none", "-v", f"{files}:/public:ro", "-v", f"{client}:/client", tag,
               "/wallet", "--experimental", "--rpc", "127.0.0.1:28665", "--manifest", "/public/manifest.bin",
               "--pin", summary["manifest_sha256"], "--state", "/client/db", "--snapshot", "/public/" + name,
               "--snapshot-pin", row["sha256"]]
        if not (client / "db").exists():
            cmd.append("--init")
        p = subprocess.run(cmd, text=True, capture_output=True, input=json.dumps(request), timeout=60)
        if success:
            p.check_returncode()
            return json.loads(p.stdout)
        require(p.returncode == 1 and not p.stdout and "stale" in p.stderr.lower(), "expected stale checkpoint")
        return None

    for name in ("base", "middle", "latest"):
        row = summary[name]
        expected = plan(manifest, receipts, row["height"])
        pages[name] = {owner: verify_pages(lambda req: query(name, req), row, owner, values)
                       for owner, values in expected.items()}
    query("base", dict(method="discover", owner=next(iter(expected))), success=False)
    return pages
