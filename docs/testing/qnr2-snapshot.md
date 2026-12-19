# Offline QNR2 application checkpoints

These examples use default v1/v2 exports. For a larger permanent
ID set, see [explicit v3 export](qnr2-paged-snapshot.md).

Before exporting, [measure the retained window](qnr2-snapshot-window.md)
on a stopped home to check the exact file size and live coin limits at
each candidate height.

To verify a portable file and [inspect its capacity](qnr2-inspection.md)
without an engine, use `qnr2-node inspect-snapshot`.
For the private disk tree used by restoration, replay and wallet
following, see [rebuilding a snapshot database](qnr2-snapshot-rebuild.md).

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
Check the first 16 bytes for the portable version. A snapshot with more
than 262,144 records needs a version 2 reader in both the node and the
wallet. Keep the original binary and full journal until the new reader
has passed recovery. Never change a magic byte to force compatibility.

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

## Capacity and compatibility

The portable checkpoint and the database built from it have separate
compatibility rules. Every new restore and the default fresh application
use the [path index](../protocol/qnr2-tree.md#local-node-keys).
An application initialized with the [resident index](qnr2-resident.md)
also exports a portable snapshot. Restoring it selects the path index.
Previously created digest-indexed databases continue in their original
layout. Each reader must support the selected layout. For any downgrade,
first verify that the intended reader accepts the portable version and
that the stopped engine retains the matching history. Rebuild into a
fresh location with that reader and independently verify its tip before
selecting it. Never roll back a validator's signing state or engine.
Keep the original files until the replacement has been checked.

Use a fresh private directory for the optional signed fixtures. The
short wallet test checks a digest from the original version 1 writer.
The next two tests share three public snapshot files. The producer
creates the directory exclusively. The wallet checks the expected
digests, every owner page and rejection of stale cursors and older
heights. Remove the disposable directory after verification.

```sh
go test -tags snapshot_scale -short -count=1 -run '^TestLargeSnapshotWallet$' ./cmd/qnr2-wallet
work=$(mktemp -d) || exit 1
export QBTC_SNAPSHOT_BOUNDARY_DIR="$work/checkpoints"
go test -tags snapshot_scale -count=1 -timeout 50m -v -run '^TestSnapshotVersionTransitions$' ./internal/qledger
go test -tags snapshot_scale -count=1 -timeout 40m -v -run '^TestSnapshotOwnerTransitions$' ./cmd/qnr2-wallet
go test -tags snapshot_scale -count=1 -timeout 3h -v -run '^TestLargeSnapshotWallet$' ./cmd/qnr2-wallet
```

The final test builds a full journal from 396,000 signed one-input
transfers followed by one more payment. At the base it retains just two
live coins. It independently checks validator signatures, committed
results, restored balances, issuance and counters, reopened execution
and a byte-identical export. It queries the historical output after its
successor spent it. This is an offline capacity test using public test
keys and simulated block times. See the separate
[sustained run](qnr2-sustained.md) for confirmation throughput.

Reserve several GiB of temporary disk space for the scale tests. The
32 MiB cap applies only to the portable file. A complete journal,
restored application, wallet index and database mappings require
additional resources. [Read-only inspection](qnr2-read-only.md)
reconstructs the canonical root in memory without an on-disk tree.

### Observed local results

Two independent arm64 processes used the same signed fixture, one on
macOS and one in a network-disabled Linux container on that Mac. Each
used `GOMAXPROCS=4`. The container had a 6 GiB memory limit.
The tests overlapped other local work. These are individual observations
with possible filesystem cache hits.

Both produced a 13,996,607-byte version 2 file with 396,005 records at
height 3,094 and SHA-256
`71da6887666f979069c7f17cfa86f792b97161c04e3c83fca4bb1cd74cbba81d`.
The AppHash was
`ea850916d4be636b1cd3eb0a09346978fe2890edf858456133c076dc7e5aa9b7`.
After replaying the next payment the reopened AppHash matched the full
journal in both environments at
`9d6044def5f555ba7ecedec68d39bb27d0c8713d552692a8a089b71a050dad73`.
Both wallets returned the original historical balance of 6,832,000
atoms before and after reopening the index.

| Measurement | macOS | Linux Docker |
| --- | ---: | ---: |
| Full audit and export, seconds | 129.58 | 99.82 |
| Restore, open, execute one block and reopen, seconds | 56.23 | 69.62 |
| Re-export and compare, seconds | 17.23 | 19.75 |
| First wallet load and query, seconds | 16.31 | 18.05 |
| Reopened wallet load and query, seconds | 16.53 | 17.68 |
| Full journal file, MiB | 2,283.34 | 2,263.90 |
| Restored application file, MiB | 353.36 | 341.57 |
| Process peak RSS observed, GiB | 2.73 | 2.59 |

The macOS measurement used the test binary's maximum resident set from
`time -l`. Linux samples read `VmHWM` every five seconds. Sampling can
miss a final peak. RSS includes database mappings and the full run,
including journal construction. It is not a per-wallet memory budget.

The separate high-coin test used three consecutive signed heights.
The wallet checked all 46,083 pages on macOS, rejected cursors from
previous files and refused to reopen height 132 after 133. Peak
wallet test RSS was 755.92 MiB. The version 1 reader at `b4a3137`
accepted both version 1 files and rejected the version 2 file
and restored database. Neither reader treated a restored database
as a full journal.

| Height | Version | Live coins | Permanent IDs | Total including header | Pages |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 131 | 1 | 245,753 | 16,390 | 262,144 | 15,361 |
| 132 | 2 | 245,753 | 16,391 | 262,145 | 15,361 |
| 133 | 1 | 245,751 | 16,392 | 262,144 | 15,361 |

The new wallet also reproduced all 67 page responses from the original
30-minute version 1 checkpoint at height 3,346. Replaying the 198,000
archived transfers from genesis with the compact audit representation
produced a byte-identical execution report. Every new permanent ID
costs 34 portable bytes and each live coin costs 94 bytes. Keep the
archive and monitor both the byte and live coin limits.
