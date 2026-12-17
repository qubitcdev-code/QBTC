# Offline QNR2 application snapshots

[Issue 209](https://github.com/qubitcdev-code/QBTC/issues/209) |
[Execution](qnr2-execution.md) | [Finality](qnr2-finality.md) |
[Recovery](qnr2-comet.md) | [Retention](qnr2-retention.md)

## Scope and trust

Use only an isolated local network with its original four fixed validators.
Retain the unmodified source and the observer archive. Export from a
verified, quiescent application at a positive committed height H. Verify the
external genesis manifest and the signed successor at H + 1. Its AppHash
authenticates the entire tree at H. Its LastBlockID references the block
whose hash is in the tree header. Its LastResultsHash commits to the
ordered empty success results for the transactions at H.

Record SHA-256 of the exact portable file independently on the trusted
host. The input digest must be supplied on every import and restart.
Consensus signatures do not authenticate the local journal chain digest,
ABCI request fingerprint or file layout. The digest binds those fields to
the original audited export. A digest obtained from the file's sender
alone does not establish trust. Also check the actual decided blocks,
request identity, chain and minimum height against the local engine before
activation. A valid old snapshot alone cannot rule out rollback.

Keep keys, validator position and signing floor, CometBFT stores, WAL,
peer configuration and coordinator files outside this format. Never restore
or roll back signing material as part of application recovery. Publication
of a ready node is a separate offline step. This format enables no public
state sync or automatic fallback to genesis replay.

## Canonical portable file

All integers use little endian unless defined by an embedded protocol.
The maximum file size is 32 MiB. Fields occur once in this order.

| Field | Encoding |
| --- | --- |
| Version | ASCII `QNR2/SNAPSHOT/1` followed by one zero byte |
| Manifest | 32-byte SHA-256 of the exact binary genesis manifest |
| Height H | uint64 in 1 through 2^63 - 2 |
| Successor | uint32 length then CometBFT v0.40.1 SignedHeader protobuf, at most 64 KiB |
| Parent journal chain | 32 bytes from H - 1 |
| Journal row H | uint32 length then the exact row, at most 1 MiB + 1 KiB |
| Decision H | 32-byte request digest then 32-byte decision fingerprint |
| Record count | uint32 in 1 through 262144 |
| Raw tree records | Strictly increasing binary keys, each followed by the exact value |

Use the pinned CometBFT protobuf encoder to reproduce the successor
byte for byte. Validate the header, every vote slot, quorum, chain,
versions and parameters using the [light verification rules](qnr2-wallet.md).
Recompute the journal row and its chain from the parent digest, height,
root and exact execution inputs. Re-encode those inputs canonically. Verify
the decision fingerprint against the original request digest and row.
Reject duplicate, missing, reordered, truncated, oversized or trailing data.

Record widths follow the execution rules. The first byte of each key
identifies its exact layout.

| Type | Key bytes including type | Value bytes |
| --- | ---: | ---: |
| C | 37 | 57 |
| H | 1 | 420 |
| I | 33 | 1 |

Include every live coin and every permanent transaction ID, even after
spending. Preserve lock heights, all genesis IDs and the full monetary
header. Rebuild the tree in an empty private database from these records.
Independently audit its canonical structure, compare the authenticated
root, sum the live coins and verify ID references and monetary conservation.
Derive validator order, powers, initial security allocation, issuance start
and deadline from the manifest. Restore height, last block time and totals
from the authenticated header. The other issuance pools remain at their
genesis allocations. Check fee credits and redeemed amounts before use.

## Local recovery

Create a new database only. Validate before publication, sync the candidate
and publish without overwriting any existing file. Keep the exact portable
payload in the restored database alongside the live tree. Reconstruct
genesis row zero and its decision from the pinned manifest. Retain both
original rows at H. Require a contiguous journal and decision index from H
through the tip. On each reopen recheck the independent digest, reconstruct
the snapshot tree, execute the suffix, compare every journal row and verify
the published tree and decision index. Commit subsequent decisions only
through the ABCI application. Keep normal full-history opening separate.

Historical roots are available for genesis and H through the tip. Earlier
nonzero heights require the archive. Exact replay at H and above remains
idempotent. Reject conflicting decisions. Permit later offline exports at
or above the current snapshot base, subject to the same verification.
Complete the engine-specific replay and compare roots and results with the
trusted head before starting consensus. On any failure leave the source
unchanged and do not activate a partial candidate.

## Acceptance

Compare a full replay and a restored application across transfers,
claims, locks, fees, replay conflicts, later exports and restarts. Require
identical AppHash, result hash, balances, permanent IDs, counters and
issuance. Reject wrong pins, manifests, successors, metadata, missing
records, corrupted bases, incomplete suffixes and occupied destinations.
Measure the retained file sizes and reopen time separately. The active
tree and permanent ID set still grow with usage.
