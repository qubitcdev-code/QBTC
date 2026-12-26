# Packed QNR2 execution journals

[Issue 241](https://github.com/qubitcdev-code/QBTC/issues/241) targets
the local cost of retaining complete execution inputs, including signed
transactions, for replay.
The experimental profile applies only to newly provisioned databases.
It does not change the protocol, commitments, transaction serialization,
fees, voting, block limits, fsync policy or consensus WAL.

## Storage and compatibility

Use `qnr2-node init --experimental --packed-journal --root NEWDIR` for
a disposable network. The optional `--resident-index` switch selects
the tree index independently. Start each home normally. A reader detects
the journal layout from the database on every open. The existing plain
layout remains the default. There is no in-place migration or automatic
retirement of an existing database. Upgrade readers before writers.

The plain journal uses the bbolt bucket `QNR2/journal/1`. A flat packed
journal uses `QNR2/journal/2` and a per-height packed journal uses
`QNR2/journal/3`. Require exactly one known layout. All use the same
big-endian height keys and the original direct 96-byte genesis row.
Readers must refuse a store with an unsupported journal version.
Portable imports continue to produce plain journals with a disk index.
They still require their independently trusted snapshot pin.

### Per-height storage

[Issue 262](https://github.com/qubitcdev-code/QBTC/issues/262) addresses
the cost of rewriting large values on a shared bbolt leaf. To try it,
initialize a fresh experimental home with all three options
`--resident-index --packed-journal --height-journal`. The last option
is init-only. Without it, packed journals keep the flat layout.

At positive heights, version 3 places each envelope in its own child
bucket under the height key. Require one direct value at the exact ASCII
key `row`. Reject flat entries, missing rows, nested values and extra
keys. Large values now occupy separate pages. An append can rewrite
nearby bucket descriptors without copying previous large envelopes.
The extra lookups and page rounding can increase read costs and disk
space. Check actual allocation, write traffic and recovery separately.
Keep the same transaction for the state changes, row and ABCI decision.
The wire version and the bytes of the packed envelope are unchanged.

For a height above the retained base and below the tip, a checkpoint
lookup checks the link to the previous row and the height. This catches
an intact envelope copied into the wrong slot. Compare the checkpoint
with independent signed replay even when this local check succeeds.

### Packed envelope

The codec uses the S2 package from `github.com/klauspost/compress`
v1.19.1, already in the module graph. See the
[S2 BSD 3-Clause license](https://github.com/klauspost/compress/blob/v1.19.1/s2/LICENSE)
for the upstream notices.

For every positive height in the packed layout, store one envelope.

| Field | Encoding |
| --- | --- |
| Method | One byte, 0 for literal, 2 for a single S2 block |
| Decoded size | Four bytes, big-endian |
| Payload | Complete canonical row, literal or compressed |
| Checksum | Four bytes, big-endian CRC32C over all preceding envelope bytes |

Bound both payload and decoded size by the existing snapshot row limit.
Require a literal to match its size exactly. Compressed payloads must
be smaller than the decoded row. Require the minimal unsigned varint
for the block's inner length and match it to the bounded outer length
before allocating the decoded row. Reject an unknown method, extra
block, padding, truncation or checksum failure.
Each block must decode independently. A writer may use literals when
compression is unprofitable. Compression output is not canonical.

The checksum detects accidental damage. Validate the decoded row with
the same execution, journal chain and exact ABCI request checks as the
plain layout. Publish the tree, journal and decision in one synchronous
transaction. Pin the exact stored tip outside bbolt-owned memory and
check it on reads. Snapshots include the original canonical bytes, so
the capacity window, portable files and application roots do not depend
on the writer or compressor. Historical decisions remain available.
During recovery, advance a decision cursor alongside the journal so
each compressed row needs one decode. Match the genesis decision, the
optional snapshot base and every subsequent height and fingerprint.
Reject gaps, unexpected keys, extra entries and malformed decisions.

## Acceptance

On the isolated Docker harness, combine `--sustain` with
`--packed-journal`. Only the four validators and the observer use this
layout. Keep the live driver and the independent replay on plain journals.
Require the same option on the standalone sustained receipt checker.
The controller must open every replica in its selected storage mode,
including all five after a cold restart when requested. Record the
selection in the ready, load, replica and publication records. Historic
receipts without this setting continue to describe plain journals.
Reject duplicate JSON fields so a single receipt cannot name two
storage profiles.

For per-height storage, add `--height-journal` to both Python commands
in the [200 TPS example](qnr2-200.md#reproduction) and to interruption
inspection. Keep `--resident-index` and `--packed-journal`. Start with a
new evidence directory. Require `height_journal` to be true throughout
the selected replica profile and match `replica-resident-packed-height`
on every database. The ordered verifier also checks the journal chain.
Historical records without this field use their original layouts. The
live driver and independent signed replay always use a plain journal.

With the [Linux Docker harness](qnr2-sustained.md) and an empty output
path, run the following. Save the printed manifest SHA-256 separately.
Compare that pin with the replay output and the archived manifest.

```sh
python3 -B qnr2_concurrent.py --node ./node --load ./load --sustain \
  --seconds 1800 --compact-validators --cold-restart --resident-index \
  --packed-journal --evidence ./packed-1800
./load verify-sustain ./packed-1800 1800
python3 -B check_qnr2_sustained.py --seconds 1800 --compact-validators \
  --cold-restart --resident-index --packed-journal ./packed-1800
```

For failure diagnostics, specify `--packed-journal` and, if selected,
`--resident-index` on `inspect_qnr2_interruption.py`. An incomplete run cannot establish
the final layout of the stopped replicas.

## Verification checklist

- Compare a plain journal with both packed index variants on identical
  input. Exercise new and existing files, invalid layouts, malformed
  envelopes, replay, duplicate or conflicting decisions, uncertain
  commits and killed processes. Reopen and compare historical roots,
  balances, wallet outputs and snapshot contents.
- Use a fixed signed workload to measure storage and replay costs,
  including any regressions. Require smaller files on the repeated-owner
  workload. Test the previous reader on a disposable packed copy.
- Run four validators and a non-voting observer from fresh genesis.
  Independently replay the original signed blocks. Verify all five
  databases at one execution height before and after cold restart.
  Reconcile results, balances and fees and keep the existing sustained
  confirmation thresholds.

For a reproducible codec comparison, run the following with the same
Go version on an idle machine.

```sh
go test -run '^$' -bench '^BenchmarkPackedJournal$' -benchmem ./internal/qledger
```

Each fixture contains 128 distinct signed single-input payments using
one, four or 128 spending keys. The benchmark excludes signing and bbolt.
It reports physical row size including the envelope alongside canonical
row size. Evaluate actual file allocation and full recovery separately.

Compression adds CPU work and savings depend on the input. The permanent
ID set and full signed history keep growing. This profile cannot bound
disk, replay time or resident memory.

For the per-height layout, append the same packed 128-transfer envelope
to separate new databases. Use the same number of synchronous writes
for both layouts. The benchmark measures the journal alone. It excludes
execution, encoding, decisions and tree updates. Compare bbolt page
allocation, write calls, live bucket size and file growth separately
from whole-device traffic in the Docker trial.

```sh
go test -run '^$' -bench '^BenchmarkHeightJournalAppend$' -benchtime=64x -count=5 -benchmem ./internal/qledger
go test -tags devnet_integration -count=1 -timeout=8m -run '^TestHeightJournalQNR2Restart$' ./cmd/qnr2-node
```

Also test an older reader against an isolated copy. Require it to
refuse version 3 without changing the file. Open a flat packed database
created by that reader with the new binary, append a block, and verify
that both binaries agree on the new tip and balances.
