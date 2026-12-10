# Local four-validator Docker regression

Run this regression against the signed QBTC wire v2 Linux amd64 candidate. It starts four equal-power validators on one internal Docker bridge and leaves all QBTC ports unpublished. Container restarts exercise process recovery and block catch-up with three validators online. The four containers share a single host and failure domain.

## Prepare the signed candidate

Use a disposable Linux Docker host or Linux VM with Python 3.10 or newer, Go as specified in [go.mod](../../go.mod), and a rootful Docker Engine. The scripts use `sudo -n docker` and `sudo -n stat` for Docker's JSON logs. The Linux host must reach the internal bridge IPs and be able to execute a Linux amd64 binary. The reference run used an ARM64 Linux VM with amd64 translation on Apple Silicon. Run the commands inside the Linux host. Keep enough disk space for the test chain and its unrotated Docker JSON logs.

Verify the GitHub attestation as described in the [candidate verification guide](testnet-package.md#verify-and-extract-a-candidate). Use the [wire v2 readiness record](public-testnet-readiness-v2.md) for the candidate's version, source revision, workflow, and trusted archive SHA-256. Keep the archive under its original name with its `.tar.sha256` sidecar. The original reference candidate is listed below.

| Field | Value |
| --- | --- |
| Version | `v0.2.0-testnet.3` |
| Source revision on `main` | `62e582e8a5c83ef46c3c2b30e4bc63fd5da81d78` |
| Packaging workflow run | [48239395926](https://github.com/qubitcdev-code/QBTC/actions/runs/48239395926) |
| Artifact name | `qbtc-node-v0.2.0-testnet.3-linux-amd64` |
| Archive SHA-256 | `f04d3c432f336a1e92b8eaf7922edda3faa9abd0766c6af35048cd397031e8c1` |

## Run the regression

From the repository root, set the absolute path and trusted SHA-256 of the verified archive. Keep the test workspace outside any checkout. The planner uses the QBTC transaction and genesis code to prepare the test payments. The harness and its child processes connect directly to the private bridge without using environment proxies.

```sh
archive=/absolute/path/to/qbtc-node-v0.2.0-testnet.3-linux-amd64.tar
archive_sha256=f04d3c432f336a1e92b8eaf7922edda3faa9abd0766c6af35048cd397031e8c1
workspace=$(mktemp -d)
go build -o "$workspace/load-plan" ./scripts/testnet-docker &&
  python3 scripts/testnet-docker/bootstrap.py "$archive" --workspace "$workspace" --archive-sha256 "$archive_sha256"
```

The bootstrap prints `DOCKER_RUN_DIR`. It makes a 25 QBTC transfer, stops the fourth validator, verifies a one-atomic-unit transfer with the three remaining voters, and then verifies the returning validator's first observed vote and the four ledgers. On success it keeps the isolated fixture running for the workload.

```sh
run=/absolute/path/from/DOCKER_RUN_DIR
python3 scripts/testnet-docker/load.py "$run" --archive "$archive" --archive-sha256 "$archive_sha256" \
  --planner "$workspace/load-plan"
```

For a newer candidate, pass its trusted digest to both commands. The original reference digest is the default if the option is omitted.

The default schedule sends one transfer every two seconds and two additional transfers every 30 seconds. It restarts a different container at minutes 6, 12, 18, and 24, holds each offline for 12 seconds, and waits for it to reach the live tip recorded at restart before proceeding. It requires all 1,018 transfers to confirm. Each outage needs at least one transfer observed before restart whose successor is above the tip recorded at shutdown and carries exactly the three online validator votes. Append `--quick` for a 100-second smoke run with the same four restarts and accounting checks. Use a fresh bootstrap for each workload since funding spends the initial change output.

The workload writes its artifacts under `DOCKER_LOAD_DIR`. Use `result.json` for confirmation latency, CPU share of one core, RSS, Docker log growth, recovery results, and the successor hashes and signer addresses used for the outage checks. `transactions.jsonl`, `resources.jsonl`, and `restarts.jsonl` contain the sampled observations. `audit.json` records signature-verified, same-height snapshot receipts and reconciles every unspent output and owner balance, cumulative fee burn, and genesis supply. Latency includes RPC and polling time through observation of the successor height. Keep generated directories private because they also contain disposable wallet keys and validator signing state.

The workload attempts to restore any stopped container when it exits. After collecting the results, remove the four disposable containers listed in `nodes.json`, then remove their bridge and image listed in the bootstrap's `result.json`. If a run ends before writing these files, use its unique `qbtc-v2-<suffix>` network and container name prefix to identify the fixture. Keep the files you need to reproduce the result.

## Reference 30-minute run

The original run on the signed candidate confirmed 900 steady and 118 burst transfers in 1,801.481 seconds including drain. All four validator containers stopped and caught up in sequence. Eight transfers were observed confirmed during each outage. The restart-to-catch-up measurements ranged from 2.202 to 2.631 seconds.

| Observation | Reference measurement |
| --- | ---: |
| Confirmation p50 / p95 / p99 | 2.501 / 3.328 / 6.255 s |
| CPU p95 across the four validators | 3.82–4.21% of one core |
| Maximum sampled RSS per validator | 179.2 MiB |
| Combined Docker JSON log growth | 11,328,501 bytes |
| Final execution height | 5278 |
| Unspent outputs | 1,029 |
| Total unspent | 98.618249999999999998 QBTC |
| Fees burned in the workload | 0.381750000000000000 QBTC |
| Total burned since genesis | 1.381750000000000002 QBTC |
| Genesis supply | 100.000000000000000000 QBTC |

All four snapshots were identical. The verified AppHash was `ad0a05952c2991b9665a0d26005065f4fae91d8c5419e6104d6cd0781cca1f27` and the results hash was `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`. Each new fixture generates its own keys and genesis, so its hashes and runtime measurements will differ from the reference values.
