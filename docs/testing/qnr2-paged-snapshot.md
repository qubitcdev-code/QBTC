# Paged QNR2 checkpoints for a private lab

The [paged file](../protocol/qnr2-paged-snapshot.md) is an optional
way to keep an application checkpoint when spent and grant IDs fill
a [default v1/v2 file](qnr2-snapshot.md). It changes the checkpoint
encoding only. It does not change execution, signatures, the live
coin limit, validator retention or the wallet's live query limits.

## Select the format

Upgrade the node, offline tools and wallet readers first. Keep the
original application and archive until recovery has passed. Keep
the signer state separate. Finish normal crash recovery, stop the
synchronized source and destination and retain the chosen height
through each local tip. Use the [ordinary recovery requirements](qnr2-snapshot.md).
The start of the checked interval must be one to 79 blocks behind
the source tip and must still exist there.

```sh
qnr2-node snapshot-window --experimental --home "$archive" \
  --manifest-pin "$manifest_sha256" --height "$first" --paged
```

Examine each candidate and choose a height also retained by the
destination. Check `fits_bytes`, `fits_coins`, `fits_ids` and
`snapshot_version`. If `latest_fitting_height` is null, none of the
checked rows fit this format. Signed participation and journal sizes
can vary by height. Do not extrapolate a lifetime from remaining bytes.
Repeat `--paged` on export. Supply `--source-pin` on both commands
when the source uses a restored database.

```sh
qnr2-node snapshot --experimental --home "$archive" --height "$height" \
  --manifest-pin "$manifest_sha256" --file "$work/paged.snap" --paged
```

Record the trusted export's `sha256` separately as `snapshot_sha256`.
Only the writer and the capacity check accept `--paged`. On read,
the trusted digest binds the format and all page boundaries. Reuse
the independently saved manifest digest, chain identity and height.

```sh
qnr2-node inspect-snapshot --experimental --manifest "$manifest" \
  --manifest-pin "$manifest_sha256" --file "$work/paged.snap" \
  --snapshot-pin "$snapshot_sha256"
qnr2-node restore --experimental --home "$compact" --height "$height" \
  --manifest-pin "$manifest_sha256" --file "$work/paged.snap" \
  --snapshot-pin "$snapshot_sha256"
```

Compare the actual byte count and both signed hashes with the chosen
row. Check the replayed tip and monetary totals before selecting the
recovered database with `start --snapshot-pin` and the usual network
settings. The [wallet](qnr2-wallet.md) uses the same `--snapshot` and
`--snapshot-pin` options as before. Start a new pagination sequence
after switching files. Reopen the wallet with its existing state.

Keep all binaries used with a paged database on a compatible version.
Earlier tools reject v3. To obtain an earlier format from a recovered
home, use `snapshot` with `--source-pin` and omit `--paged`. Check that
the state still fits v1/v2. Never overwrite the original source or
rewind the engine, signing floor or wallet checkpoint to force a downgrade.

## Plan local resources

| Budget | Default | Paged |
| --- | ---: | ---: |
| Portable file | 32 MiB | 96 MiB |
| Live coins | 262,143 | 262,143 |
| Permanent IDs | Limited by total bytes | 2,097,152 |
| Bytes per ID in the file | 34 | 32 |
| Maximum sorted leaf digest array | 64 MiB | 144 MiB |

The v3 base still has a separate 32 MiB limit. The 64 ID pages each
hold at most 32,768 IDs. Inspection reports `id_pages`,
`max_permanent_ids` and `remaining_permanent_ids` in addition to total
and remaining bytes. The file is read into memory. Plan additional
space for the record sort, runtime, wallet index and database mappings.
Restore needs a new application database and temporary reconstruction
space. The [full audit](qnr2-snapshot-rebuild.md) still scales with
record count. The page count is a finite budget. Ongoing transfers
consume permanent IDs even when the live coin count stays constant.

## Local acceptance

Use the same checkout for all commands. The ordinary tests include
pin failures, reordered and duplicated IDs, malformed stored pages,
a return to the default format and an owner index comparison.

```sh
go test -count=1 ./internal/qtree ./internal/qledger ./cmd/qnr2-node ./cmd/qnr2-wallet
go test -count=1 -short -tags=snapshot_scale \
  -run '^TestPagedSnapshotBeyondLegacyLimits$' ./internal/qledger
```

On a Linux Docker host use Linux binaries for its architecture.
Run on an isolated bridge with four validators and a non-signing archive.

```sh
work=$(mktemp -d) || exit 1
for name in node load wallet
do
  CGO_ENABLED=0 go build -trimpath -o "$work/$name" "./cmd/qnr2-$name" || exit 1
done
python3 -B scripts/testnet-docker/qnr2_checkpoint.py \
  --node "$work/node" --load "$work/load" --wallet "$work/wallet" \
  --window --inspect --paged --evidence "$work/evidence"
```

The script restores two stopped validators and verifies all five
applications after 50 payments. It measures separate archive and
restored windows, reconstructs the ordinary file from the paged
bytes, and compares signed inspection and wallet discovery.

The larger test uses local test keys, signed claims, a consolidation
and chained payments under simulated block times. Reserve several GiB
of memory and tens of GiB of free temporary space. The optional fixture
directory must be new. Only public snapshots and the manifest are saved.

```sh
work=$(mktemp -d) || exit 1
export QBTC_PAGED_FIXTURE_DIR="$work/signed"
go test -count=1 -v -tags=snapshot_scale -timeout 3h \
  -run '^TestPagedSnapshotBeyondLegacyLimits$' ./internal/qledger || exit 1
go test -count=1 -v -tags=snapshot_scale -timeout 30m \
  -run '^TestPagedSnapshotOwners$' ./cmd/qnr2-wallet
```

Use the same fixture directory for both commands. The second test
checks the pinned files against independent output and balance
expectations for all four owners. To run both checks with the short
fixture, add `-short` to **both** commands and use a new directory.
These deterministic digests are for the test keys only. Never use
them to select a local validator checkpoint.

## Reproduced example

The signed scale fixture has three live outputs at both heights. Two
claims and one consolidation fund the long sequence of transfers.
The base block has no transactions. The next block
moves 951,004 atoms to the second owner and charges one atom.

| Height | IDs | Default bytes needed | Actual v3 bytes | ID pages | First owner (atoms) | Second owner (atoms) |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 8,202 | 1,049,000 | 35,681,001 | 33,583,009 | 33 | 951,089 | 1 |
| 8,203 | 1,049,001 | 35,686,427 | 33,588,433 | 33 | 84 | 951,005 |

The last pages contain 424 and 425 IDs. Both checkpoints exceed the
default file size and the default reconstruction count limit. The
capacity check predicts the default lengths without writing a file.
The recovered application replays the payment and one more empty
block, reopens at height 8,204 and exports the base byte for byte.
The test also checks that requesting an ordinary export at height
8,202 fails without publishing a file.

The two large files exercise 33 pages with simulated block times.
The structural boundary tests cover 64 pages and rejection of a 65th.
The separate Docker rehearsal exercises a smaller state in live
consensus. Measure network throughput separately.
