# Rebuilding a private QNR2 snapshot database

[Offline inspection](qnr2-read-only.md) and historical address discovery
can verify the portable records in memory. Restoration, scratch replay
and a wallet following signed blocks need a mutable tree. This change
applies to initial reconstruction of that tree in a fresh private
database. Normal edits continue to use the incremental algorithm.

## Construction and publication

1. Verify the independently supplied inputs and the signed successor
   under the existing [checkpoint rules](../protocol/qnr2-snapshot.md).
   Derive the genesis row from the manifest. At height one verify its
   chain digest against the checkpoint parent.
2. Require an empty database under exclusive ownership. Create the
   existing `paths/1` layout and remove the root in the same transaction.
   A database left between commits cannot be read as an empty tree.
3. Check the record count against the framed payload before allocating
   leaves. Traverse in strict key order across all batch boundaries.
   Write at most 4,096 records per transaction. Each record contributes
   two 32-byte digests to a sort over the entire input. Default snapshots
   cap this array at 64 MiB and the file at 32 MiB. The optional
   [paged format](qnr2-paged-snapshot.md) uses a separate bounded
   reconstruction profile. All three formats use the same tree layout.
4. Reconstruct the canonical tree from sorted leaf paths. Visit children
   before their parent. Address each node by the existing incoming edge,
   using zero bits for the root and the parent branch depth plus one
   elsewhere. Sort each group of up to 4,096 nodes by storage key.
   Nearby paths share pages even though the original record keys seldom
   have nearby hashes. Both bulk writes use a 90 percent target page fill.
   Subsequent transactions keep the standard database settings.
5. Require the reconstructed root to match the signed AppHash. Finish
   storing the paths and write the root last. Read the database back in
   a separate transaction. Recompute the tree from the stored records,
   check each encoded node, reject orphans and validate all grant IDs,
   coin references, header values and monetary totals.
6. A matching root alone cannot publish a database. Follow the original
   [restoration procedure](qnr2-snapshot.md) for the journal, decisions,
   sync, exclusive publication and engine replay. A live follower exposes
   no owner view until verification succeeds.

Discard the private candidate on any build failure. Start again with
a fresh database. A forced process exit can leave a staging file.
Never promote one manually or delete an active home. A failure syncing
the directory after exclusive publication still requires inspecting the
complete file. No existing database is converted in place. Portable
versions, encoded records, path keys, proofs and consensus are unchanged.
The physical database page layout can differ.

## Validation

From the repository root, run the focused tests and storage comparison
on a local disk with adequate space.

```sh
go test -race -count=1 ./internal/qtree ./internal/qledger
GOMAXPROCS=3 go test -run '^$' -bench '^BenchmarkSnapshotBuild$' \
  -benchtime=1x -benchmem -count=1 ./internal/qtree
```

- Compare all raw keys, values and encoded paths with incremental insertion
  at 4 and 16 KiB page sizes. Close and reopen, check inclusion and absence
  proofs and compare subsequent deletions, updates and insertions. With N
  nonempty records there are 2N - 1 nodes. Exercise 2,048 and 2,049 records
  for the first node boundary and 4,095 through 4,097 for the raw boundary.
- Roll back each of the six transactions after initialization for 4,097
  records. On Unix, kill separate children after the first record batch,
  after the first node batch and immediately before the root transaction.
  Reopen each partial file. Check the committed counts and reject root
  reads, preview and audit. A fresh retry must pass.
- Alter validly framed records beyond a batch boundary and recompute the
  external file digest. The signed commitment must reject the result.
  Check cleanup and retry of both restoration and the wallet follower.
  Also check invalid amounts and missing IDs with matching tree roots.
- Run the [signed capacity tests](qnr2-snapshot.md#capacity-and-compatibility)
  for both portable versions, grants, claims, a later
  spend and byte-identical re-export. Run both compact and resident node
  restart tests with `-tags=devnet_integration`.

## Synthetic storage comparison

The benchmark uses the same sorted permanent ID records and a fresh
synchronous path database for each build. It times construction and the
complete tree audit. It excludes key generation, the expected commitment,
file open and close, signature checks, monetary checks and later edits.
Run it on the same machine and filesystem when comparing versions.
Cumulative page allocation includes pages reused across transactions.
Write counts come from bbolt transaction statistics. File length includes
unused space. None of these counters directly measures physical SSD writes.

An Apple Silicon run used Go 1.25.6, `GOMAXPROCS=3` and one
iteration per case. Each pair lists incremental insertion followed by
direct reconstruction. These are observations on a single host.

| Permanent IDs | Page size | Cumulative page bytes | Write calls | File bytes |
| ---: | ---: | ---: | ---: | ---: |
| 33,000 | 4 KiB | 51,056,640 / 10,305,536 | 12,460 / 2,544 | 35,532,800 / 16,777,216 |
| 33,000 | 16 KiB | 54,558,720 / 11,976,704 | 3,340 / 759 | 35,340,288 / 16,777,216 |
| 198,000 | 4 KiB | 1,095,819,264 / 61,128,704 | 267,118 / 15,072 | 124,321,792 / 67,416,064 |
| 198,000 | 16 KiB | 1,420,361,728 / 70,959,104 | 86,722 / 4,479 | 143,720,448 / 67,633,152 |

## Signed checkpoint comparison

Use one manifest and one checkpoint for both builds. Keep independent
pins for both files. For this comparison the [two-hour run](qnr2-two-hour.md)
provided a 27,170,876-byte version 2 checkpoint at height 15,656. It
covered 792,000 transfers, 793,024 permanent IDs and 1,024 live coins.
The two-hour run predates the change. This experiment measures local
database reconstruction using that file.

1. Compare the incremental implementation from
   [the preceding change](https://github.com/qubitcdev-code/QBTC/pull/233)
   and this builder. Use Go 1.25.6 on Apple Silicon with `GOMAXPROCS=3`
   and 16 KiB pages. In a fresh directory time `RestoreSnapshot`.
   In a separate process time `OpenSnapshot` on the resulting file.
   Time each API call through return. Restore includes internal sync,
   close and publication. The reopen timer stops before the caller
   checks the tip and closes the handle. Exclude caller setup and record
   peak RSS for the entire process.
2. Compare the tip and signed successor, including the results hash.
   After close read all six buckets in database order. Compare the
   length-framed bucket names and key-value pairs. All eight files
   contained identical logical contents, with 794,049 raw records and
   1,588,097 path nodes. Check file length and allocated bytes separately.
3. For a separate run per build count completed bbolt `writeAt` calls
   and sum the byte counts actually returned. Include temporary replay
   databases. Verify that reopening leaves the restored file digest
   unchanged. These counters describe logical writes at the database
   interface. OS buffering, metadata, device traffic and wear are
   outside this measurement.
4. Without instrumentation run three pairs per build, alternating the
   build that goes first in each round. Report the median duration and
   highest peak RSS. Processes share the OS file cache. This is a
   single-host comparison with warm inputs.

The repository benchmark above reproduces the synthetic comparison.
The signed measurement used a local timing harness and private lab
files. A fresh network generates different keys and commitments. For
comparison with this particular input, the original revision and
SHA-256 digests were as follows.

| Item | Identifier |
| --- | --- |
| Original revision | `5b346a7a76bb6368551bea7101ae2438c71753ba` |
| Manifest | `9e5b8dcad6ed7974fe1cd9a902df5139c969a2bb43c5e252b636cf54393f6709` |
| Checkpoint | `17223a4204ac6ecccfff84553f3ce4f1a2328cf324b187224bba1bf5a4dfb312` |
| Logical contents | `c0e5d5070ba4879ac8dfccb64997cab12c0df91c961d2832b05daa12d723d4c0` |

For the content digest, prefix each bucket name with ASCII `B` and
its byte length. Prefix each key-value pair with ASCII `R`, key
length and value length, then append the key and value. Encode each
length as eight lowercase hexadecimal digits with leading zeroes.
The digest is a test comparison only. The signed commitments and
independently pinned inputs remain mandatory.

| Stage | Build | Median seconds | Peak RSS (MiB) | Logical bytes written | Write calls |
| --- | --- | ---: | ---: | ---: | ---: |
| Restore | Incremental | 48.811 | 1,077.0 | 16,723,460,096 | 1,018,657 |
| Restore | Direct | 9.129 | 563.8 | 324,435,968 | 18,136 |
| Reopen | Incremental | 33.215 | 1,320.9 | 16,696,066,048 | 1,018,652 |
| Reopen | Direct | 3.939 | 746.8 | 297,107,456 | 18,131 |

The restored file occupied 478,035,968 and 250,314,752 allocated bytes
respectively, computed as `st_blocks * 512`. The corresponding file
lengths were 494,829,568 and 267,108,352 bytes. RSS comes from the
three uninstrumented runs per cell. Logical write counters cover the
entire extra process for each stage, including closing its databases.
The reopen writes came from a temporary replay database.

For this input the reduction in restore time was 81.3 percent and the
reduction in allocated space was 47.6 percent. Cost still depends on
total input size and the number of permanent IDs. This change neither
extends the snapshot size limit nor removes validation on reopen.

## Local recovery regression

This run used the [sustained test](qnr2-sustained.md) for 1,800 seconds
with `--compact-validators --resident-index --cold-restart`. The stock
runner removes temporary homes on exit. Before cleanup a local harness
retained the stopped first validator's configuration, application and
synchronized engine stores in an isolated directory without signing
keys. The manifest pin was recorded separately before collection.

The offline check exported the agreed height from this compact home,
inspected it, restored a separate application database alongside the
original and verified it against the local engine. It then reopened
that database and exported the same height again. The original
application file stayed unchanged. A blank engine cannot perform this
restore. For a standalone rehearsal use the [snapshot
procedure](qnr2-snapshot.md) with a stopped, synchronized compact home
or run `qnr2_checkpoint.py` with the wallet and inspection options.

One local ARM64 Docker VM with six vCPUs and 12 GiB of memory ran four
validators and an archival observer. With 110 payments offered per
second, 197,874 reached confirmation inside the window and the final
126 within another 1.167 seconds. All 198,000 confirmed once. The
slowest rolling minute contained 6,080 confirmations (101.333 per
second). Median, p95 and p99 end-to-end times were 0.987, 1.324 and
4.306 seconds. Three block sync send timeouts near second 13 accounted
for 774 bytes of text log growth during the load. These observations
describe one run and do not isolate the cost of reconstruction.

All five stores agreed at height 3,887 before and after cold restart.
They reached height 3,900 in 59.662 seconds after restart. Fees totaled
3,696,000 atoms, with 1,843,922 credited and 1,852,078 burned. The
1,024 live outputs held 99,999,999,999,996,304,000 atoms. The version 1
snapshot contained 199,024 permanent IDs and occupied 7,034,185 bytes.
The independent restore and re-export yielded the same bytes. Both
wallet reads covered 67 pages. The Linux and macOS inspectors agreed
on all 24 fields, including the application and results hashes.
