# QNR2 live execution and workload acceptance

[Issue 195](https://github.com/qubitcdev-code/QBTC/issues/195) extends the
isolated QNR2 experiment to actual CometBFT decisions. No public ports,
migration, external services, mainnet activation or Web changes. The
coordinator cannot vote. Four validators and a non-signing observer use
different persistent homes on one internal Docker bridge. This exercises
process isolation on one host, not independent operation.

## Acceptance before reporting results

Pin a fresh manifest, engine version and validator set. Keep private payout
and consensus keys outside evidence. Start from the 100 QBTC mining grant.
Use one outstanding transaction at a time. Rotate the grant through the
four payout owners, paying 8 to 32 atoms per transfer. Every fifth operation
claims the next slot's accumulated parent entitlement with a one-atom charge.
Require both types, no unrelated transactions and no duplicate effects.
Retry identical bytes only. Stop submitting after 1,800 monotonic seconds
of mixed load, drain pending operations and require progress throughout.
Short runs are smoke tests only. Restart validators individually at spaced
intervals and wait for catch-up before another outage. Sample container CPU,
memory and log size and retain restart events. Keep the observer online.

Measure client latency from initial submission through verified inclusion
and separately through the signed successor that commits the result. Replay
from genesis using the observer's blocks and signed commits. Require exact
previous AppHash and results at every height, including height one. Verify
both the ordered embedded votes and finality at the requested heights.
Rebuild the live tree independently and reconcile per-owner UTXOs, gross,
burns, credits and outstanding rewards. Obtain the same signed successor
from all five RPCs and require agreement on its hash, application state and
results. Preserve the signed history and independently verify it offline.
A local signed successor establishes the agreed execution commitment.
Audit the local durable replicas separately to detect storage divergence.

## Reproduction

Use a disposable directory on a local Linux Docker host with Python 3.11+
and Docker access as root or via passwordless sudo. On Apple Silicon, use
a local Linux arm64 guest with the Docker Unix socket. Cross-build on the
Mac with GOOS=linux and GOARCH=arm64 and copy the binaries and scripts
to the guest. The subnet 172.29.195.0/24 must be unused. Only the private
bridge carries node traffic. No host ports are published.

```sh
work=$(mktemp -d)
CGO_ENABLED=0 go build -trimpath -o "$work/node" ./cmd/qnr2-node
CGO_ENABLED=0 go build -trimpath -o "$work/load" ./cmd/qnr2-load
python3 -B scripts/testnet-docker/qnr2_live.py --node "$work/node" --load "$work/load" --evidence "$work/evidence"
"$work/load" verify "$work/evidence"
python3 -B scripts/testnet-docker/check_qnr2_live.py "$work/evidence"
```

Use --seconds 60 and a different evidence directory for a single-restart
smoke test. The 30-minute checker must reject the shorter profile.
Use the default 1,800-second profile for acceptance. Stop validators
0 through 3 after 240, 660, 1,080 and 1,500 seconds respectively.
Leave each process stopped for 25 seconds. Confirm continued transactions
and absent votes from the signed history. A height catch-up sample alone
does not prove that the node has resumed voting. Verify subsequent votes.

The driver broadcasts through the observer RPC and polls block and commit.
Admission is not confirmation. Inclusion includes fetching and verifying
the block, executing locally and recording the signed evidence. Confirmation
also includes fetching and verifying its successor. With one transaction in
flight this measures serial client latency, not maximum network throughput.
The service interval includes final drain and comparison time. Preload and
postload resource samples bound log growth. CPU and memory are samples,
not continuous maxima. Report Docker memory separately from process RSS.

## Independent checks

The Go verifier checks the live signed chain and compares the reconstructed
report with report.json. The manifest is a trust anchor. Pin its digest
and the expected chain ID outside the archive. The five RPC responses
authenticate the same successor. They cannot establish host independence.
The harness separately reopens each stopped database and checks the retained
historical root after journal recovery. This includes the observer.

The Python checker must run after the Go verifier. It checks exact receipt
hashes and heights against signed transactions, recomputes the single grant
rotation and payout balances, and verifies the observed workload interval,
restart order, absent votes, resumed signatures, durable roots and resource
samples. Timing, process identity, host observations and database check
logs are local measurements. The signatures do not attest those facts.
Do not copy the temporary homes, seeds or validator state into evidence.
