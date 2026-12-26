# QNR2 live local nodes

[Issue 195](https://github.com/qubitcdev-code/QBTC/issues/195) exercises the
experimental QNR2 ledger through CometBFT. Provision one new local network.
Never reuse another home, publish ports or mount the coordinator on a node.

## Provision and launch

Build with `go build -o qnr2-node ./cmd/qnr2-node`. Set ROOT to a missing
directory under a private parent. Run:

```sh
./qnr2-node init --experimental --root "$ROOT" --port-base 28656
./qnr2-node start --experimental --home "$ROOT/node0"
```

By default the application indexes tree nodes on disk. On a disposable
network, `init --resident-index` selects a [memory-resident index](qnr2-resident.md)
for all five homes. Budget memory for every permanent ID and for a second
index during recovery. The setting persists in the new application database.
Separately, `init --packed-journal` selects [lossless per-block storage](qnr2-packed-journal.md)
for the execution journal. With both options, `--height-journal` can
isolate large rows in separate buckets. Upgrade readers before using it. Existing
databases keep their original layout.

Start node1 through node4 in separate processes. For Docker mount only each
node's home, and pass `--docker-subnet 172.30.0.0/24` on every start for
that isolated private bridge. Substitute the chosen RFC 1918 /24 if needed.
Node i listens on .10+i for P2P at base+2i and HTTP RPC at base+2i+1.
Without the subnet flag all listeners bind IPv4 loopback. No public service,
peer exchange, state sync or external trust bootstrap is intended.

On a stopped observer only, `start --trim-observer-wal` requests
[sealed WAL cleanup](../protocol/qnr2-retention.md#optional-observer-maintenance)
on this one startup. The choice is independent of application storage.
Leave it off to keep standard observer startup behavior. Reusing a Docker
container also reuses its start command on every restart.

Initialization prints the chain ID. It chooses a random nonce and UTC
whole-second genesis time. Four independent ML-DSA-65 consensus signers
have unit power. Node4 only observes. Transport identities use Ed25519.
The private coordinator directory holds genesis.json, manifest.bin and
slot0.seed through slot3.seed (32 raw bytes each) for the corresponding
payout owners in sorted validator address order. These indices need not
match home numbers. The single initial mining grant is 100 QBTC to payout
slot zero, spendable from height one. Never archive seeds, private keys
or homes. Retain only public evidence.

## Acceptance

Require exclusive initialization, private files, separate signing roles,
identical canonical genesis and independently opened QNR2 stores. Reject
malformed identities, mismatched genesis, missing ledgers and regressed
signer positions. Before signing after restart, compare application and
engine tips, authenticate the last stored decision and verify available
execution responses. Allow valid in-flight commits recoverable by CometBFT.
The position floor cannot detect restoring an entire cloned home.

Check status, block, commit and broadcast_tx_sync on private RPC. A successful
broadcast is admission only. Confirm transfers and claims by signed block
inclusion and the following header's application and result commitments.
Run for 1,800 seconds, rotate validator downtime, then reconcile all five
homes at one common execution height. Retain latency, CPU, memory and log
measurements. This single-host experiment cannot establish independent
operator behavior or production capacity.
