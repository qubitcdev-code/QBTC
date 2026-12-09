# Testnet deployment measurements

Record measurements on the same independently operated network used for the [release rehearsal](https://github.com/qubitcdev-code/QBTC/blob/main/docs/testing/public-testnet-readiness.md). Include the candidate version and source revision, archive SHA-256, manifest digest, chain ID, node roles, OS, architecture, CPU model, core count, memory, and storage type. Describe the transaction counts, test window, and whether the network was otherwise idle.

## Commit size and verification

After the transfer is authenticated, use its recorded execution height. The following captures the reference node's commit at that height. Retain the original RPC response with the report.

```sh
curl --fail --silent --show-error --get --data-urlencode "height=$height" \
  "$reference_rpc/commit" > commit.json
go run ./cmd/qbtc-commit-metrics --manifest testnet-manifest.json \
  --height "$height" --samples 100 < commit.json > commit-metrics.json
```

Run the command from the reviewed source checkout. It checks the commit using the manifest-derived validator set and QBTC's full verifier. Compare the reported chain ID, height, and block hash with the transfer evidence. The size is the serialized protobuf commit in bytes. The timing statistics measure repeated full commit verification with the manifest and response already in memory. Median and p95 use nearest ranks. Retain vote counts because absent signatures change the work and size.

## Confirmation and catch-up

- Measure elapsed time from immediately before submitting the test transfer to independently authenticating it from the observer after the successor is available. Use a monotonic clock on one measurement host. Record the submission and verification commands, observation interval, and transfer receipt. Report the observation and replay overhead with the end-to-end result.
- Start a fresh observer home and choose a fixed reference execution height with a signed successor before starting the clock. Record the target and the source peer. Stop timing when the fresh observer independently verifies that height. Keep the elapsed time and the verified block hash and AppHash. Record the node's initial and final state and whether it was processing other blocks during the measurement.

## Resource samples

During those same windows, periodically record CPU use and resident memory for each running node process. Use the same interval and sampling method across comparable runs. For example, record a timestamp and the output of `ps -p "$pid" -o pid=,pcpu=,rss=,etime=` on the operator's host. Record RSS in KiB and retain the original samples. Keep startup and catch-up samples with their corresponding event times.

Record a failed or unfinished measurement as FAIL or PENDING in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24). Measurements from disposable local fixtures establish the procedure. Use deployment results for the public testnet gate.
