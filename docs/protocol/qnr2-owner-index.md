# QNR2 historical owner discovery

[Issue 210](https://github.com/qubitcdev-code/QBTC/issues/210) |
[Light wallet](qnr2-wallet.md) | [Live discovery](qnr2-follow.md) |
[Local operations](../testing/qnr2-wallet.md)

## Source and trust

An optional local index answers one question. Which outputs belonged to
a given 32-byte owner at execution height H? The operator selects one
immutable snapshot at startup and independently pins both the manifest
and the snapshot file by SHA-256. Use the wallet's existing fixed validator
set and trusted clock. Keep the state directory private and protect it
against deletion, replacement and rollback.

Require the complete snapshot reader to validate the file digest, network,
format, unique keys, all state records, conservation and the reconstructed
application root against the quorum-signed successor at H + 1. A missing
coin changes the root. A duplicate record must fail before constructing
a map. Never infer completeness from a collection of membership proofs,
individual receipts, the observer's transaction index or a reported sum.

The [default formats](qnr2-snapshot.md) and the optional
[paged format](qnr2-paged-snapshot.md) use these rules.
The default version follows the record count and can decrease after consolidation.
Keep the signed height checks across version changes. Discard all old
page cursors when changing the pinned file.

Index each live coin exactly once using the owner in its authenticated
record. Include unspent genesis grants, ordinary transfer outputs and
redeemed claim outputs. Keep the original outpoint and first eligible
height. An ordinary output starts at its inclusion height. A claim output
starts one height later. A genesis lock can extend further. Exclude spent
outputs, historical ID markers, unredeemed entitlements and burned fees.
There is no change to the coin tree, transaction IDs, consensus or issuance.

## Snapshot lifetime

Build the complete owner index before serving requests. Abort startup on
either missing option, failed verification, arithmetic overflow or a
conflicting checkpoint. Cache sorted outpoints and exact sums in memory.
Rebuild from the pinned file on each startup. A change to the file while
the process runs cannot change any page.

Record the latest accepted snapshot's signed successor and its SHA-256
in one transaction, separately from the live checkpoint. A wallet that
has never used discovery has neither record. Reject a missing half,
digest mismatch or invalid signature on every reopen, including starts
without a snapshot file. Local metadata cannot detect rollback or
deletion of both records together. Protect the state directory externally.

Reject lower snapshot heights, different blocks at equal
height, non-increasing times across heights, inconsistent adjacent links
and timestamps more than five seconds ahead of the local clock. Check
consistency with the live checkpoint while permitting a historical file
older than that checkpoint. The historical method never advances or
rewinds the live checkpoint. Opening without a snapshot keeps the
ordinary light wallet available. Check new live headers and receipts
against the saved successor even in this mode. A saved successor alone
cannot answer discovery requests.

## Query and pagination

Use the existing loopback wallet endpoint or standard input. Supply
`method` equal to `discover` and `owner` as exactly 64 lowercase hex
digits. Optional `min_height` is a canonical positive decimal string in
the signed 64-bit range. Optional `cursor` is the previous page's
`next_cursor`. Reject all other fields. The service neither contacts
the observer nor accepts file names in a request.

Return the standard signed checkpoint fields and these additional fields.

| Field | Meaning |
| --- | --- |
| `historical` | Always true |
| `snapshot_sha256` | Lowercase hex digest of the pinned file |
| `owner` | Requested owner ID |
| `total_outputs` | Integer count of all unspent outputs for this owner at H |
| `total_atoms`, `total_qbtc` | Exact unsigned decimal strings across all pages, including locked value |
| `offset` | Zero-based integer position of the first result |
| `coins` | Up to 16 present outputs in the existing wallet format, including `first_height` |
| `next_cursor` | Opaque continuation, omitted at the end |

Order by the 32 transaction ID bytes ascending, then by unsigned numeric
output index ascending. A nonterminal page contains exactly 16 outputs.
Only a continuation at an existing page boundary is valid. Bind it to
the chain, owner, snapshot digest, execution height, successor commitment
and position. Identical inputs reproduce the same pages after restart.
Reject malformed, mismatched or obsolete continuations. Cursors provide
pagination consistency and grant no access rights.

For an owner with no coins, return an empty array, count and offset zero,
both sums as `"0"` and no continuation. With no verified index or an
unmet minimum height return an error. Never fall back to a partial list
or a newer state. The result is historical even when H matches the live
tip. Use fresh signed point proofs and the normal transfer preview before
spending. The trusted local service vouches for enumeration. Pages alone
cannot prove completeness to an independent remote client.

## Acceptance

Compare all pages with a full scan and signed point proofs at the same
height. Cover multiple owners, values above 64 bits, exact single atoms,
locks, spent grants, claims, empty results and page boundaries at 16 and
17 outputs. Reject changed or truncated snapshots, duplicate records,
omitted coins, mixed cursors, stale minimum heights, wrong pins and
rollback after restart. Exercise one missing checkpoint record, a damaged
digest and a live restart without the snapshot. Confirm that historical
reads preserve live state and that a failed index load never publishes a
partial page. Verify a claim's net output and its first eligible height,
including a validator with rewards but no unspent outputs.
