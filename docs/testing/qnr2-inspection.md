# Offline QNR2 snapshot inspection

[Issue 227](https://github.com/qubitcdev-code/QBTC/issues/227) |
[Snapshot format](../protocol/qnr2-snapshot.md) |
[Recovery procedure](qnr2-snapshot.md)

## Purpose

Check a portable checkpoint and measure how much space remains under
the existing byte and live coin limits. The command runs without a node
home, RPC endpoint, wallet state or signing keys. It reports a verified
historical execution. It cannot establish the latest network height,
the absence of a newer checkpoint or the availability of the local
block history needed for restoration.

## Inputs and trust

Obtain the SHA-256 digest of the exact public genesis manifest and
the digest of the original audited snapshot from trusted records.
Keep those records separate from the two input files. Never take both
files and both expected digests from an untrusted sender. The signed
successor authenticates the execution commitments. The independent
snapshot digest also binds the local journal and the serialized
decision identity.

Build at the repository root. Supply the recorded digests as
`MANIFEST_PIN` and `SNAPSHOT_PIN`.

```sh
go build -o ./qnr2-node ./cmd/qnr2-node
./qnr2-node inspect-snapshot --experimental \
  --manifest ./manifest.bin --manifest-pin "$MANIFEST_PIN" \
  --file ./current.snap --snapshot-pin "$SNAPSHOT_PIN"
```

Use regular, stable input files. Supply each named option once. Both
digests must be lowercase, nonzero, 64-character hexadecimal strings.
The manifest must fit the existing QNR2 grant limit. The portable file
must fit 32 MiB for v1/v2 or 96 MiB for the optional
[paged format](qnr2-paged-snapshot.md). Allow memory for those bytes, the decoded manifest,
the journal row and 64 bytes of leaf digests per record, plus runtime
overhead. The reader checks the manifest, exact file
bytes, canonical encoding, signed successor, execution commitments,
reconstructed tree, genesis IDs and monetary invariants. The
[read-only check](qnr2-read-only.md) requires no writable scratch
directory. Restore and live replay still need database storage.

## Result

On success stdout contains one JSON object. On validation failure expect
a nonzero exit and no JSON. Always check the exit status. The result
contains no owner list or signing material.

| Fields | Meaning |
| --- | --- |
| `chain_id`, `manifest_sha256`, `snapshot_sha256` | Network and exact inputs |
| `height`, `successor_height` | Execution H and its signed successor H+1 |
| `app_hash`, `results_hash` | State and ordered execution results for H |
| `snapshot_version`, `snapshot_bytes` | Canonical portable version and actual length |
| `max_snapshot_bytes`, `remaining_bytes` | 33,554,432 for v1/v2 or 100,663,296 for v3, and that limit minus the file length |
| `live_coins`, `max_live_coins`, `remaining_live_coins` | Live outputs including locked coins, 262,143 and the unused slots |
| `permanent_ids`, `records` | All retained IDs including genesis and the total of IDs, coins and one monetary header |
| `gross_atoms`, `burned_atoms`, `live_atoms`, `unclaimed_atoms` | Gross equals burned plus live plus unclaimed |
| `issued_atoms` | Six cumulative pool totals in protocol order |
| `rewards_atoms`, `fees_atoms`, `redeemed_atoms` | Four cumulative values per field, in manifest slot order |

Amounts are decimal strings in atoms. Use exact integer arithmetic.
Heights, byte sizes and counts are JSON integers. Preserve integer
precision when reading them. All reported monetary values describe H,
even when the exporting application advanced beyond H.

A v3 report also includes `id_pages`, `max_permanent_ids` and
`remaining_permanent_ids`. Each ID occupies 32 bytes on disk.
Check the independent ID count and base budget even with bytes left.

The v1/v2 boundary is 262,144 total records. Version 2 permits more
permanent IDs without raising either limit. Spending multiple coins can
return a later snapshot to version 1. Each ID occupies 34 record bytes,
each live coin 94. The latest block, certificate and live set can all
change. Unused bytes and coin slots therefore cannot predict remaining
transfers or a date of exhaustion.

## Acceptance

- Compare a signed v1 fixture and signed v1/v2/v1 scale fixtures with the
  original execution, including consolidation and claims. Compare a
  high-ID snapshot against signed replay, a restored database and wallet
  output enumeration.
- Check exact totals, including values beyond 64-bit range, zero entries,
  spent grants and cumulative counters. Check byte and coin limits
  independently.
- Reject incorrect or missing pins, duplicate options, invalid files,
  noncanonical versions, corrupted records even with recomputed file
  digests and damaged signatures. Preserve input bytes. Reject any failed
  reconstruction before producing a report.
- Run the ordinary package tests and the
  [signed boundary test](qnr2-snapshot.md#capacity-and-compatibility).
  The integration test compares the inspection with an independent
  header fetched before shutdown and a historical wallet page at H.
  The high-ID wallet test spends another output at H+1, so its newer
  balance must differ from the inspection.

```sh
go test -count=1 ./internal/qledger ./cmd/qnr2-node
go test -tags snapshot_scale -short -count=1 \
  -run '^TestLargeSnapshotWallet$' ./cmd/qnr2-wallet
work=$(mktemp -d) || exit 1
export QBTC_SNAPSHOT_BOUNDARY_DIR="$work/checkpoints"
go test -tags snapshot_scale -count=1 -timeout 50m \
  -run '^TestSnapshotVersionTransitions$' ./internal/qledger
go test -tags snapshot_scale -count=1 -timeout 40m \
  -run '^TestSnapshotOwnerTransitions$' ./cmd/qnr2-wallet
go test -tags snapshot_scale -count=1 -timeout 3h \
  -run '^TestLargeSnapshotWallet$' ./cmd/qnr2-wallet
go test -tags devnet_integration -count=1 -timeout 12m \
  -run '^Test(Compact|Resident)QNR2Restart$' ./cmd/qnr2-node
```

## Measured offline checks

The small and high-ID wallet fixtures used 256 and 396,000 transfers.
The first returned a 713,853-byte v1 file at height 2. The second
returned a 13,996,607-byte v2 file at height 3,094. In each case
the wallet at H matched the inspection. Restoration replayed the
additional spend at H+1. Both re-exports matched their originals.

The inspector and wallet checked all three signed files. Restoring
the height 132 v2 snapshot and applying the consolidation produced
the same height 133 v1 file as the full application. Across all
funded owners, 46,083 pages matched the expected outputs.

| Height | Format | Coins | IDs | Records | Bytes |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 131 | 1 | 245,753 | 16,390 | 262,144 | 24,456,527 |
| 132 | 2 | 245,753 | 16,391 | 262,145 | 23,678,187 |
| 133 | 1 | 245,751 | 16,392 | 262,144 | 23,688,627 |

A separate recovery exercise used one stopped home retained locally
from the [two-hour Docker run](qnr2-two-hour.md#measured-two-hour-run).
The standard controller removes its temporary node homes. Its public
evidence does not include a snapshot. The extra exercise exported
height 15,656, verified successor 15,657 and restored through 15,670.
The SHA-256 digest of the exported file was
`17223a4204ac6ecccfff84553f3ce4f1a2328cf324b187224bba1bf5a4dfb312`. Reopening
the restored database and exporting again gave identical bytes.
The original database digest was unchanged.

| Capacity | Used | Remaining |
| --- | ---: | ---: |
| Portable v2 bytes | 27,170,876 | 6,383,556 |
| Live outputs | 1,024 | 261,119 |

The file contained 794,049 records, including 793,024 permanent IDs.
The app and results hashes, all six pool amounts, credits, rewards,
redemptions and supply totals matched the signed replay at H. Each
wallet pass returned 67 pages for the four funded owners and one
empty owner. The coin amounts and first heights matched the original
payment history. A cursor for the wrong owner and a minimum height
of H+1 were rejected.
