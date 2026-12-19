# QNR2 experimental state tree

This is a candidate for [QIP 190](https://github.com/qubitcdev-code/QBTC/issues/190)
on fresh local networks only. It has no activation height or migration procedure.
It does not change QNR1, the existing ledger, or earlier commitments.

## Rules

The execution layer supplies nonempty, namespaced binary keys and canonical
values, including network and version binding, height and monetary records.
An empty value is present. Deletion is distinct. A block supplies one final
operation per touched key, after ordered execution. The root commits to the
resulting map, independent of operation order and database layout.

Use SHA-256 throughout. Define H(tag, fields...) as SHA-256 of the ASCII
prefix "QNR2/tree/", one ASCII tag byte and the concatenation of the fields.
There is no terminator. Integers are unsigned and big endian.

* The empty root is H(E).
* The path is H(K, key), indexed from bit 0 (most significant) to 255.
  Distinct keys colliding on a path must fail.
* A singleton has digest H(L, path, H(V, value)).
* Otherwise find the first bit d at which paths differ. Partition by that
  bit into left (0) and right (1), recursively applying the same rule.
  The digest is H(B, uint8(d), prefix, left digest, right digest).
  The prefix occupies 32 bytes, retaining only the first d bits of a path
  with all remaining bits zero. Neither child is empty.

This compressed tree uses exactly 2n - 1 nodes for n positive entries. The
256-bit hash width is an experimental choice, subject to separate review
before any production use. No external proof or cross-chain format is defined.

## Storage and acceptance

Persist raw records, the current root and execution metadata in one
synchronous bbolt write transaction. Disk indexes persist their authenticated
nodes in that same transaction. The optional
[resident index](#resident-nodes) reconstructs them from the records.
Abort on any error.
Check the root against the expected checkpoint. Validate touched paths and
records, collapse unary branches after deletion and discard superseded nodes.
Do not enumerate the state for normal reads or updates. Historical retention,
replay and signed header verification belong to the caller.

An independent full audit sorts paths from raw records, recursively partitions
them and checks all expected nodes, node count and root. It runs off the normal
execution path. The caller must separately check application invariants and
the trusted checkpoint, since a locally consistent tree alone proves neither.

### Local node keys

[Issue 219](https://github.com/qubitcdev-code/QBTC/issues/219) adds a
second local index. Neither node keys nor bucket names are hashed into
the tree. Both layouts store the same 65-byte leaf and 98-byte branch
preimages. Always check each node against the digest in its parent or
the expected root. Keep the same journal, ABCI decision, durable commit
boundary, proof bytes and portable snapshot versions.

* Existing files without a layout marker keep the `qnr2.tree.nodes`
  bucket and use the entire node digest as key. Open, write and audit
  them in place. Never infer a new layout from the number of records.
* By default, fresh QNR2 application trees use `qnr2.tree.paths` with
  `layout = paths/1` in `qnr2.tree.meta`. Reject unknown markers, missing
  components and both node buckets appearing together. A digest-only
  reader must fail on the missing digest bucket. There is no in-place conversion.
  Keep a compatible copy before switching builds. Use an independently
  pinned portable snapshot and the normal offline recovery checks when
  rebuilding a new database. Downgrading requires compatible local
  storage and must never rewind the signer or the engine.

The root location has length zero in bits. For a child reached from a
branch at depth d, take the first d + 1 bits of every descendant path.
Append one 1 bit, then zero bits through the end of that byte. Use
most-significant bits first. The resulting key is 1 through 33 bytes.
For example, the root key is `80`, the one-bit paths 0 and 1 use `40`
and `c0`, and a full 256-bit path appends the byte `80`.

Replace changed ancestors at their incoming locations. On splitting a
compressed edge, move the original subtree root under the new branch.
On collapse, authenticate the surviving child, remove its old location
and promote it into the branch location. Descendants of a moved node
retain their keys. Check newly occupied locations for conflicts. Batch
edits remain private until all touched records and nodes validate.
The independent audit derives every expected key from sorted raw leaves
and parent depths, then checks exact bytes, node count and root.

Acceptance requires both layouts to agree after mixed edits, branch
splits and collapses, rollback, restart and independent audit. Reject
misplaced, duplicated, missing and damaged nodes. Compare actual bbolt
page allocations, write calls and spills with identical synchronous
commits and page sizes, separately from workload and device statistics.
Recheck previously signed blocks, a portable snapshot and cold recovery
on a local network before selecting the new layout.

See the [storage comparison](../testing/qnr2-storage.md) for the
reproduction commands, measured costs and compatibility checks.

Acceptance requires fixed digest vectors, agreement with full reconstruction
under mixed edits and permuted insertions, rejection of corrupt records and
nodes, and identical roots after rollback and reopen. Benchmark one deletion
plus one insertion at constant live sizes against full reconstruction with the
same edits and durability settings. Report time and allocations separately
from end-to-end transaction processing.

```sh
go test -count=1 ./internal/qtree
go test -run '^$' -bench BenchmarkTree -benchmem -benchtime=20x -cpu=1 ./internal/qtree
```

### Resident nodes

[Issue 226](https://github.com/qubitcdev-code/QBTC/issues/226) adds an
opt-in local layout for a fresh application. Mark the metadata with
`layout = resident/1`. Require `qnr2.tree.data` and the root in
`qnr2.tree.meta`. Reject either disk node bucket, a missing marker,
an unexpected value or a malformed root. There is no in-place migration.
The marker stays outside the state commitment.

Load the authenticated nodes by sorting the hashed raw records, computing
the canonical partitions and checking the stored root. Independently
reexecute the journal on a separate tree, checking every commitment,
the final raw records and monetary invariants. Use a separate index for
each database. Check the database, committed version and root on access.
Proofs and touched paths still authenticate the exact node preimages.

Hold the ledger lock through the return of the write transaction.
Keep edited nodes private and publish them in a bbolt commit callback.
Never serve the staged index inside the same transaction. A rollback
leaves the prior index unchanged. On uncertain commit, stop serving
and reopen. A crash after the durable write can discard the whole index.
Reconstruct it on every open. Never persist a second authoritative
copy or accept an index supplied by a peer.

Only ABCI Commit can extend a journal with a decision index. Full
audits validate its continuity and fingerprints. Require the index
on an application replica. Reject a missing bucket even if the remaining
records would form a valid plain replay store. The offline host
still needs a separately verified signed successor to trust a checkpoint.

Acceptance includes equality with both disk layouts across mixed batches,
proofs, rollback, crash recovery and portable export. Check memory costs
against the permanent ID count before using this
[local profile](../testing/qnr2-resident.md).

## Component measurements

One Apple M1 Max run with Go 1.25.6 on macOS arm64, using the benchmark
command above. Each entry is the mean of 20 operations. Each timed
operation swaps one 41-byte record between two keys and commits once.
The second mode performs the identical edit and a full audit in the same
transaction before committing. This isolates the additional cost of the
audit. It does not compare against a previous chain version.

| Records | Incremental ms | Incremental B/op | With audit ms | With audit B/op |
| ---: | ---: | ---: | ---: | ---: |
| 1,000 | 10.00 | 306,012 | 12.21 | 860,402 |
| 10,000 | 11.92 | 533,106 | 25.72 | 9,317,193 |
| 100,000 | 12.26 | 949,377 | 226.22 | 109,179,294 |

These are short, warm-path storage measurements. Go heap allocations
include bbolt work. The fixture excludes signing, execution, replay,
consensus and network delays. It does not predict throughput or tail latency.
