# Testnet deployment measurements

Record measurements on the same independently operated network used for the [release rehearsal](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/public-testnet-readiness-v2.md). Include the candidate version and source revision, archive SHA-256, manifest digest, chain ID, node roles, OS, architecture, CPU model, core count, memory, and storage type. Describe the transaction counts, test window, and whether the network was otherwise idle.

## Commit size and verification

After the transfer is authenticated, use its recorded execution height. The following captures the reference node's commit at that height. Retain the original RPC response with the report.

```sh
curl --fail --silent --show-error --get --data-urlencode "height=$height" \
  "$reference_rpc/commit" > commit.json
./qbtc-node commit-metrics --manifest testnet-manifest.json \
  --height "$height" --samples 100 < commit.json > commit-metrics.json
```

Run the command from the verified archive root. The measurement works offline against the captured response. For earlier candidates without `qbtc-node commit-metrics`, run `go run ./cmd/qbtc-commit-metrics` with the same arguments and input from the matching reviewed source checkout.

The command checks the commit using the manifest-derived validator set and QBTC's full verifier. Compare the reported chain ID, height, and block hash with the transfer evidence. The size is the serialized protobuf commit in bytes. The timing statistics measure repeated full commit verification with the manifest and response already in memory. Median and p95 use nearest ranks. Retain vote counts because absent signatures change the work and size.

## Confirmation and catch-up

- Measure end-to-end time from immediately before invoking `qbtc-node send` to independently authenticating the transfer after its signed successor is available. Use a monotonic clock on one measurement host. Keep the commands, observation interval, and authenticated receipt.
- Also record the time until the admission receipt and its `verified_input_height`. This interval includes full-history input verification before broadcast. Record when the observer first sees the signed successor and when independent authentication finishes. Keep the observation method and polling interval so the time to signed finality can be interpreted separately from client replay and observer verification.
- Start a fresh observer home and choose a fixed reference execution height with a signed successor before starting the clock. Record the target and the source peer. Stop timing when the fresh observer independently verifies that height. Keep the elapsed time and the verified block hash and AppHash. Record the node's initial and final state and whether it was processing other blocks during the measurement.

## Resource samples

Sample each node during the confirmation and catch-up windows. Record readings at the beginning and end of each window and at a fixed interval in between. Keep the UTC timestamps with the monotonic event times, target execution height, and proof for that window. Use the same sampling interval and method across comparable runs.

For a node that writes to an append-only log file, set `pid` to the node process ID, `node_home` to the directory passed to `--home`, and `node_log` to the file receiving the node logs. Run the sample commands on the node host.

```sh
date -u '+time_utc=%Y-%m-%dT%H:%M:%SZ'
LC_ALL=C ps -p "$pid" -o pid=,pcpu=,rss=,etime=
wc -c < "$node_log"
du -sk "$node_home/data"
```

Retain the raw samples. Read the process fields as PID, CPU percentage reported by the host's `ps`, resident memory in KiB, and elapsed process time. Record the host or container sampling method and its CPU denominator. If the host's `ps` lacks these fields, use the local process monitor or, on Linux, sample process CPU time and RSS from `/proc`. If the process restarts, record the old and new PIDs and the restart times, and keep samples from both runs. For a fresh home where the data directory or log file does not yet exist, record an absent file or directory as a zero baseline. Mark unreadable or missing samples during operation as incomplete.

- For logs, report the start and end byte counts and their difference. If logs rotate, include bytes added to each segment before compression or deletion. If a log collector replaces the file, measure the bytes it records for this node during the window and document the method. If bytes from some segments are unavailable, mark the result incomplete.
- For chain data, report the start and end allocated KiB and their difference from `du -sk`. This covers the ledger and consensus data under `data`. Record any pruning or compaction during the window because it affects the net change. If the log file is stored under `data`, record that overlap.

Record a failed or unfinished measurement as FAIL or PENDING in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24). Measurements from disposable local fixtures establish the procedure. Use deployment results for the public testnet gate.
