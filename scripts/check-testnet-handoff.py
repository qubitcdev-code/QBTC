#!/usr/bin/env python3
"""Exercise shared genesis assembly through its operator CLI."""

import argparse
import copy
import json
from pathlib import Path
import subprocess
import sys
import tempfile


def write(path, data):
    path.write_text(json.dumps(data))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin", type=Path, required=True)
    parser.add_argument("--operator-root", type=Path, default=Path(__file__).resolve().parents[1],
                        help="source checkout or extracted operator archive")
    args = parser.parse_args()
    script = args.operator_root / "scripts/assemble-testnet-genesis.py"
    template = args.operator_root / "genesis/testdata/devnet-v2.json"
    manifest = json.loads(template.read_text())
    roster = {
        "genesis_time": manifest["genesis_time"],
        "allocations": manifest["allocations"],
        "operators": [
            {"identity": {"node_id": f"{number:040x}", "validator": validator},
             "endpoint": f"192.0.2.{number}:26656"}
            for number, validator in enumerate(manifest["validators"], 1)
        ],
    }

    with tempfile.TemporaryDirectory(prefix="qbtc-handoff-check-") as temporary:
        root = Path(temporary)
        roster_file = root / "roster.json"
        write(roster_file, roster)

        def assemble(output, *options):
            return subprocess.run(
                [sys.executable, script, "--bin", args.bin, "--roster", roster_file,
                 "--params-from", template, "--output", output, *options],
                capture_output=True, text=True, timeout=60,
            )

        first = root / "first"
        result = assemble(first)
        assert result.returncode == 0, result.stderr
        handoff = json.loads((first / "handoff.json").read_text())
        reordered = copy.deepcopy(roster)
        reordered["operators"].reverse()
        reordered["operators"][-1]["endpoint"] = "[::ffff:c000:201]:26656"
        write(roster_file, reordered)
        second = root / "second"
        result = assemble(second, "--expected-manifest-sha256", handoff["manifest_sha256"],
                          "--expected-peer-plan-sha256", handoff["peer_plan_sha256"])
        assert result.returncode == 0, result.stderr
        outputs = ("testnet-manifest.json", "genesis.json", "peer-plan.json", "handoff.json")
        assert all((first / name).read_bytes() == (second / name).read_bytes() for name in outputs)

        def reject(reason, *options):
            path = root / "rejected"
            result = assemble(path, *options)
            assert result.returncode != 0 and reason in result.stderr, result.stderr
            assert not path.exists()

        reject("manifest SHA-256 differs", "--expected-manifest-sha256", "0" * 64)
        reject("peer plan SHA-256 differs", "--expected-peer-plan-sha256", "0" * 64)
        repeated = copy.deepcopy(roster)
        repeated["operators"][1]["endpoint"] = "[::ffff:192.0.2.1]:26656"
        write(roster_file, repeated)
        reject("duplicate endpoint")

        invalid = copy.deepcopy(roster)
        invalid["operators"][1]["endpoint"] = "[::ffff:0.0.0.0]:26656"
        write(roster_file, invalid)
        reject("endpoint must be a unicast address")

    print("Shared testnet handoff checks passed.")


if __name__ == "__main__":
    main()
