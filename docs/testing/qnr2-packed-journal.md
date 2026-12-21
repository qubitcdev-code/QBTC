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

The plain journal uses the bbolt bucket `QNR2/journal/1`. The packed
journal uses `QNR2/journal/2`. Exactly one is allowed. Both use the
same big-endian height keys and the original 96-byte genesis row.
Older readers require the plain bucket and must refuse a packed store.
Portable imports continue to produce plain journals with a disk index.
They still require their independently trusted snapshot pin.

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
