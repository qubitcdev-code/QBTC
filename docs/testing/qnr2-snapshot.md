# Offline QNR2 application checkpoints

Use only disposable [QNR2 homes](qnr2-node.md). This flow requires a
stopped, already synchronized CometBFT engine. It cannot provision a new
validator, repair the consensus database, replace signer state or bootstrap
from an untrusted peer. Keep the full observer and the original application
until the candidate passes recovery. Use a single copy of each signing key.

## Trust and limits

Keep the SHA-256 of the original coordinator manifest separately. Choose a
positive execution height H still in the local block store, one to 79
blocks behind the clean local tip T. Both the source and the destination
must retain H through their respective tips. The successor H+1 authenticates
H. A mismatched signed header, engine gap, pending decision or application
mismatch is fatal. Finish ordinary crash recovery before trying again.
See the [snapshot format](../protocol/qnr2-snapshot.md) for size limits.

Use a new file in a private directory on a local filesystem supporting
atomic hard links and directory sync. Use the same command version for
all processes. Start and offline commands take an exclusive home lock.
Never run old binaries against the same home concurrently.

```sh
qnr2-node snapshot --experimental --home "$archive" --height "$height" \
  --manifest-pin "$manifest_sha256" --file "$work/state.snap"
qnr2-node restore --experimental --home "$compact" --height "$height" \
  --manifest-pin "$manifest_sha256" --file "$work/state.snap" \
  --snapshot-pin "$snapshot_sha256"
qnr2-node start --experimental --home "$compact" --snapshot-pin "$snapshot_sha256"
```

Use the trusted export's lowercase `sha256` for `snapshot_sha256`.
Pass the normal network and timing options on start. Restore targets a
compact validator only. It checks H against the actual local decision,
replays H+1 through T and verifies the recovered database on reopen before
publishing `data/qnr2-<sha256>.db` without overwriting any file.
The signed successor authenticates each prior execution. The local engine
state and saved ABCI response bind the final execution at T.
A fresh export from a restored database requires `--source-pin` with
its original digest. Always pass the expected snapshot pin when starting
that branch of application history. Without a pin, start still selects
`qnr2.db` and applies the normal engine checks. Never rewind engine or
signer files to match a stale application. A failed sync can leave a
complete but unconfirmed file. Inspect it offline before retrying.

## Acceptance

On a stopped four-validator lab, export from a complete journal, restore
onto a compact home, and compare the signed checkpoint, execution roots,
result hashes, full balances, supply and fee counters at equal heights.
Verify the original database and signing position are unchanged. Reject
a second publication, incorrect height, wrong pins, a missing successor,
a truncated file and concurrent access. Restart the restored validator,
commit more transfers, verify catch-up, then re-export its newer checkpoint.
Measure the portable size, database file lengths and application reopen
times separately. These measurements exclude CometBFT storage. Historical
queries below the restored base are unavailable. This is explicit, offline
recovery and requires separate retention planning for the original files.

## Reproduction

Run the loopback check on a supported Linux or macOS host. Run the Docker
check on a local Linux Docker engine with Linux binaries for its architecture.
Use new output paths and a private working directory.

```sh
go test -tags devnet_integration -timeout 6m -count=1 -run '^TestCompactQNR2Restart$' ./cmd/qnr2-node
CGO_ENABLED=0 go build -trimpath -o "$work/node" ./cmd/qnr2-node
CGO_ENABLED=0 go build -trimpath -o "$work/load" ./cmd/qnr2-load
python3 -B scripts/testnet-docker/qnr2_checkpoint.py \
  --node "$work/node" --load "$work/load" --evidence "$work/checkpoints"
```

The script stops a private five-node lab, recovers one validator from
the observer, spends all 50 grants, checks all five reopened replicas
and compares a second export with a full replay. It preserves public
evidence including `summary.json` and removes the disposable homes and
snapshots. The reported `open_us` measures an application open in the
current process with possible filesystem cache hits. It excludes export,
restore, suffix execution and engine checks. File sizes are logical bytes.
The balance digest hashes the compact JSON object of nonzero balances
with lexically sorted lowercase owner IDs and decimal atom strings.

A second recovery uses a snapshot from the first nonempty block of
that load. It restores a different validator, replays real payments
after the snapshot and compares the resulting journal with the full
one. The independent Python replay checks the original scheduled
transfers against each lane, payout, reward and fee.

The loopback check forcibly stops the validator again after switching
to the restored application and verifies its next restart. An interrupted
offline operation can leave hidden staging paths named
`.qnr2-restore-*` or `.qnr2-snapshot-*`. They are never startup targets.
Inspect them with the home stopped and remove only confirmed remnants of
your own interrupted operation.
