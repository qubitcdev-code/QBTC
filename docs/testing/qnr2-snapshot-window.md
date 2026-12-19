# Choosing a retained QNR2 snapshot height

Use `snapshot-window` before [offline export](qnr2-snapshot.md) to
find a height that fits the [portable format](../protocol/qnr2-snapshot.md).
It measures a stopped local database. To check a file that already
exists, use [offline inspection](qnr2-inspection.md).

## Measure a stopped home

Use the same source revision and [disposable QNR2 lab](qnr2-node.md)
as for export. Finish crash recovery, synchronize the home and stop
its node. Keep the original application, engine, archive and signer
state. Record the trusted manifest digest independently.

Set `first` to a positive execution height in the local block store,
at or above the application base. The engine must retain every block
from there through its stable tip T. The gap T - first must be 1
through 79. A compact validator can retain less than the maximum.
For example, choose T - 1 to check only the newest candidate.

```sh
qnr2-node snapshot-window --experimental --home "$archive" \
  --manifest-pin "$manifest_sha256" --height "$first"
```

For a validator already using a recovered database, include the
independently saved digest of the portable file used to restore it.
Omitting `--source-pin` selects the original application.

```sh
qnr2-node snapshot-window --experimental --home "$compact" \
  --manifest-pin "$manifest_sha256" --height "$first" \
  --source-pin "$previous_snapshot_sha256"
```

Both commands acquire the home lock. They open the selected application
and check its agreement with the engine, including the signed successors,
decisions and ABCI results. They do not sign blocks, start networking,
switch databases or publish files. Opening a full journal can require
a full audit. The [size calculation](../protocol/qnr2-snapshot-window.md)
counts the tip once and reverses the suffix in memory.

## Read the result

The fields below describe default v1/v2 selection. Add `--paged`
to measure the [v3 page budget](qnr2-paged-snapshot.md) and repeat
that option on export. The two reports can select different heights.

Use the JSON only after a successful exit. Verify `chain_id`,
`manifest_sha256` and `tip`. The rows cover every height from
`first` through T - 1, in ascending order. T needs a later signed
successor and cannot be measured yet.

- `required_bytes` includes framing, the actual certificate, the journal
  row and every state record. It excludes the database and scratch space.
- `fits_bytes` and `fits_coins` separately check the inclusive
  33,554,432-byte and 262,143-live-output limits. A fitting row gives
  `snapshot_version`. More than 262,144 records requires v2.
- `latest_fitting_height` selects the last row within both limits.
  A JSON `null` means no height **in the checked interval** fits.
  Inspect earlier retained heights if available. An invalid source
  or an unverifiable suffix fails the command.
- Compare `app_hash` and `results_hash` at the same height. Allow for
  different seen commits at the tip of each node. Certificate sizes
  and file digests can differ between those sources.

Choose a fitting height that the destination still retains. Run the
ordinary export explicitly with that height while the source is still
stopped. Use the same `--source-pin` for a recovered source. Verify
the actual size, file digest and signed state before restoring. A row
cannot establish that sufficient disk space or the destination's
history will still be available later.

When an output split exceeds the coin limit, a consolidation can make a
later height fit. An empty block can reduce the journal contribution.
Neither removes permanent transaction IDs. If the IDs alone exceed the
byte budget, preserve the existing archive and any verified checkpoint
with its replay history. Never trim the ID set or rewind signer state.

## Reproduce

Run the normal tests, then the optional signed fixtures on a host
with several GiB of free disk space. Use a fresh temporary directory.
Leave `QBTC_SNAPSHOT_BOUNDARY_DIR` unset unless also running the
[wallet compatibility checks](qnr2-snapshot.md#capacity-and-compatibility).

```sh
go test -count=1 -run '^TestSnapshotWindow' ./internal/qledger ./cmd/qnr2-node
go test -tags snapshot_scale -short -count=1 -run '^TestSnapshotWindow' ./internal/qledger
go test -tags snapshot_scale -count=1 -timeout 3h -v \
  -run '^Test(SnapshotVersionTransitions|SnapshotWindowExactBytes|SnapshotWindowPermanentIDs)$' ./internal/qledger
```

The tagged tests use signed local transactions and simulated block times.
They check replay and capacity independently of network throughput.
To compare exports with both live engine histories, run on an isolated
Linux Docker host with binaries built for its architecture.

```sh
work=$(mktemp -d) || exit 1
for name in node load wallet
do
  CGO_ENABLED=0 go build -trimpath -o "$work/$name" "./cmd/qnr2-$name" || exit 1
done
python3 -B scripts/testnet-docker/qnr2_checkpoint.py \
  --node "$work/node" --load "$work/load" --wallet "$work/wallet" \
  --window --inspect --evidence "$work/evidence"
```

The rehearsal checks all 50 payments and five replicas. The optional
`--window` step copies only the identity, selected application, retention
marker if present and stopped engine databases into private staging
directories. It checks the source database digest, counts IDs and coins
independently, and compares four exports per source, including each
source's own T - 1. See `windows` and `window_exports` in `summary.json`.

## Signed boundary cases

| Height | Live coins | Permanent IDs | Required bytes | Result |
| ---: | ---: | ---: | ---: | --- |
| 131 | 245,753 | 16,390 | 24,456,527 | v1 |
| 132 | 245,753 | 16,391 | 23,678,187 | v2 |
| 133 | 245,751 | 16,392 | 23,688,627 | v1 |
| 143 | 262,143 | 17,485 | 25,673,267 | v2 |
| 144 | 262,144 | 17,486 | 25,256,220 | Too many live coins |
| 145 | 262,142 | 17,487 | 25,266,611 | v2 |
| 1,882 | 261,531 | 240,413 | 33,554,432 | v2 |
| 1,883 | 262,141 | 240,541 | 33,554,433 | One byte over |
| 1,884 | 262,141 | 240,541 | 32,834,367 | v2 |

The first six rows share a history. The next three belong to a separate
fixture. Each successful row matches an actual export. The over-limit
rows give the required byte count computed from signed data. Each failed
export left its destination absent. Replaying from the preceding fitting
checkpoint reproduced the subsequent rows.

A third signed fixture kept only three live coins. At height 7,708
with 986,000 permanent IDs, the actual v2 file used 33,539,001 bytes.
All 41 later candidates through 7,749 exceeded the byte budget. The
last one, an empty block with 991,024 IDs, required 33,709,817 bytes.
A scan starting at 7,709 returned a null latest height. A failed export
left no file. Restoration from 7,708, replay, reopening and the next
spend agreed with the full journal.

A separate Docker run compared the restored validator and archive at
heights 3 through 16. The eight actual exports matched both reports at
heights 3, 9, 13 and 16 (21,145, 48,277, 39,019 and 19,511 bytes per
source). All five reopened replicas agreed at execution height 13.
These file sizes describe this run. Different block contents, timing
and participation can produce different sizes.
