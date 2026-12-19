# QNR2 live owner queries

[Issue 221](https://github.com/qubitcdev-code/QBTC/issues/221) |
[Historical discovery](qnr2-owner-index.md) |
[Execution](qnr2-execution.md) |
[Wallet operation](../testing/qnr2-wallet.md)

## Trust and opt-in

Run only on the isolated local test network. The wallet can opt into
`--follow` with an independently pinned manifest and a verified local
snapshot. The usual light client and historical `discover` remain available.
Only `discover_live` replays complete new blocks. This mode consumes
temporary disk, memory and CPU for local execution. It requires no
validator keys or extra authority for the RPC operator.

Use the same four fixed validators, trusted local clock and protected
wallet state as the light client. A single observer can withhold newer
blocks or report a recent older checkpoint. A reply identifies a verified
execution height and the signed successor the wallet accepted. It does
not guarantee global recency, future spendability or an independent proof
of enumeration to a remote user.

## Advance to one target

1. Reconstruct the complete authenticated tree of the pinned v1 or v2
   snapshot at height H in a private, disposable database. Keep the
   historical address index immutable. Its signed header at H + 1 already
   fixes the first new block ID. Retain the checked time of H.
2. On a fresh query read one signed target from the observer. The target
   stays fixed throughout the request. Use the normal light checks,
   including a maximum age of 60 seconds, a maximum future skew of
   5 seconds, the last saved live checkpoint and the requested minimum
   execution height. Reject a target below the base, a conflicting block,
   a time regression or an inconsistent adjacent link. A valid older
   snapshot can bootstrap replay but cannot bypass target freshness.
3. Process at most 128 consecutive new heights per request. From an
   authenticated execution at h, fetch the entire block at h + 1.
   Match its rederived full block ID to the already checked successor.
   Verify the commit, embedded last commit, consensus parameters, parent
   ID, median time and transaction body commitment with the full block
   verifier. At the first step the signed successor supplies the parent
   part set and its parent hash must match the snapshot state. Verify
   every next signed header, including its link, validator slots, quorum
   and increasing time. Check consistency at every height crossed with
   the retained wallet checkpoints.
4. Execute the original ordered transactions with the same ledger rules,
   including signatures, duplicates, grants, locks, claims, fees and
   rewards. Check the authenticated old root, every new AppHash and the
   ordered success results hash against the signed successor before
   accepting the block. Process empty blocks too. Only net coin changes
   affect the index. A coin created and spent in one block leaves no
   output. Rebuild sorted pages and exact sums for affected owners only.
5. Never publish a partial result. A private verified prefix may be
   reused after a failed request. While following, reject new latest
   queries below that verified prefix, including status, point proofs
   and transfer previews. A still-fresh page explicitly pinned to the
   durable checkpoint can finish at its original height. Before replay
   crosses that checkpoint, reconstruct its complete owner index, even
   after a restart. Keep all changes beyond it private until success.
   The 128-block limit uses the index at the start of the request.
   Recheck target freshness and durably advance the wallet checkpoint
   before serving.
   Check the deadline and target age again after persistence. A late
   commit retains the complete verified height and returns no page.
   Preserve the old index on a failed update. An uncertain checkpoint
   write disables the wallet until reopen. On restart reconstruct from
   the pinned snapshot and check the saved live checkpoint. The scratch
   database is never trusted as durable state.

Replay beyond 128 new blocks from the last published index requires
a newer trusted snapshot. This also applies after a restart when the
base is again the original snapshot. In one process successive calls
can advance past 128 blocks cumulatively. A single request never loops
on a moving tip. A missing block, bad proof, pruned history, expired
target or deadline produces an error without a balance. The request
deadline remains 20 seconds. The live index has the snapshot reader's
262,143-coin limit. Permanent IDs still accumulate in the temporary tree.

## Requests and continuations

Use the existing local wallet JSON endpoint or standard input. Supply
`method` equal to `discover_live`, an `owner` and optional `min_height`
using the historical formats. On a first page the wallet normally reads
the latest reported signed header. Supplying `at_successor` instead pins
the read to the exact successor hash of the current durable wallet
checkpoint. This lets several owners share one height. An optional
`cursor` also selects that checkpoint. Neither parameter can select
an arbitrary past or future height. Reject all other fields.

Use the original numeric output order within each transaction ID,
16 results per page and exact decimal amounts including locked value.
Return the checkpoint, `historical: false`, `base_height`,
`base_snapshot_sha256` and `expires_at` equal to the signed time plus
60 seconds. Each coin identifies its `first_height`. The cursor uses
a separate live domain and binds the base snapshot digest, owner, chain,
execution height, successor, root and position. Reject cross-mode,
cross-owner, stale and malformed cursors. Any method advancing the live
checkpoint invalidates older live pages. The historical index, its
cursors and its own checkpoint remain unchanged. Always refresh point
proofs and preview the signed inputs before spending.

## Acceptance

- Match every page to independent execution for a fixed signed height,
  including genesis locks, empty owners, more than 16 outputs, fees,
  claimed outputs with delayed eligibility and same-block spending.
- Reject missing, reordered, substituted or inconsistent blocks, bad
  votes, transaction signatures, wrong links, mismatched commitments,
  a different network, stale targets and mixed cursors. Check interrupted
  replay, retries, restarts and publication errors without partial pages.
- Exercise the 128-block boundary and repeated queries past that limit.
  An older base must never reset the saved live height. Historical results
  must stay byte-identical while the live index advances.
- Run the existing private four-validator checkpoint exercise with the
  wallet enabled. Check all owners at a common signed height after the
  workload, compare to the independently reconstructed spend plan and
  match the signed application and result hashes to an observer export.
