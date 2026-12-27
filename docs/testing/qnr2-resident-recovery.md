# Full-history recovery with a resident index

[Issue 251](https://github.com/qubitcdev-code/QBTC/issues/251) covers
the cost of restarting the experimental [resident
profile](qnr2-resident.md). The existing [tree rules](../protocol/qnr2-tree.md),
journal and ABCI formats, authentication checks, issuance, fees and
durable commit boundaries stay unchanged.

## Acceptance

1. Replay the same signed history through the previous temporary database
   and the new in-memory reconstruction. Compare the exact checkpoint,
   ordered journal digest, all intermediate roots, balances, fee credits,
   burns, claims, live supply and issuance. Test plain and packed journals,
   genesis, empty blocks and dependent transfers in one block.
2. Reject an invalid signature even after the journal chain, checksums and
   decision fingerprints are made consistent with the changed bytes.
   Reject an incorrect intermediate root with the original final root,
   duplicate spends, inconsistent decision records and damaged durable
   state. An unsuccessful recovery must never publish a usable tip.
3. Verify unchanged portable snapshot exports and pinned imports, reopen
   after interrupted recovery, and cover live storage crash boundaries.
   Check that the regular resident restart needs no scratch directory.
   Run the package tests with the race detector.
4. Measure repeated opens of the same closed, unmodified database on the
   same machine with each implementation. Report time, peak memory and
   scratch disk use. Separate application replay from engine startup,
   archive verification and any later offline audit.
5. Repeat the [30-minute Docker trial](qnr2-200.md) on an isolated network
   with four equal validators and a non-signing archive. Require all
   existing confirmation and recovery checks. Compare a common execution
   height on every replica before and after the cold restart, including
   signed successor commitments, ordered journal history and all accounts.
   Require measured improvement in recovery time. A short run or a
   component benchmark alone cannot establish this result.
6. For [bounded read-ahead](https://github.com/qubitcdev-code/QBTC/issues/258),
   verify that an earlier execution error wins over a later malformed
   row. Reject gaps and surplus decisions. Interrupt replay with a
   pending read, then repeat the audit and reopen the same database.
   Compare both matched open time and time to resume progress with
   five cold processes against the original profile.

## Scope

Select the disposable memory tree only for full-history resident stores
with no snapshot pin and no snapshot export in progress. Reconstruct the
tree from the manifest and authenticated execution inputs, independently
of the index rebuilt from durable records. Validate every decision,
authorization, monetary transition, root and chain digest in height order.
Recheck the durable tree and all records against the result before
publishing the recovered state. The scratch tree never supplies a live
index, persistent checkpoint, cached authorization or external trust pin.

Keep the temporary database for disk indexes, snapshot recovery and
exports. There is no migration or new command-line switch. Budget for
both the permanent index and the reconstruction during a restart. Memory
grows with the permanent ID set and live records, independently of the
number of old journal bytes. An interrupted reconstruction starts over
from the original database.

## How the replay works

1. Load and check the durable resident index as before. Start a separate,
   empty Patricia tree and derive its first records from the manifest.
   Compare the complete genesis row.
2. A single reader owns the journal and decision cursors inside one
   read transaction. It can decode and check the next bounded row while
   the previous block executes. An unbuffered handoff limits read-ahead
   to one row. Borrowed slices remain read-only until the reader has
   stopped and execution has finished. Join the reader before reusing
   either cursor or closing the transaction, including on failure.
   Only the ordered executor advances the reconstructed state.
   The regular block executor
   reads coins and ID markers from this second tree, with the normal
   overlay for earlier transactions in the block. The tree checks each
   visited node against its digest once per block. Untrusted inputs cannot
   supply nodes, hashes or cached authorizations.
3. Apply the final record changes in memory. The tree owns its keys and
   values, collapses empty branches and recomputes the canonical digest
   of each changed node once. Compare the root and ordered chain digest
   with the row before advancing. Preserve the exact decoded and stored
   bytes of the tip for subsequent pinning.
4. After the last row, audit the original index and durable records,
   including all coin values, permanent IDs, header and supply totals.
   Publish only that original index with the independently computed tip.
   An error discards all progress in the second tree.

## Spend checks during resident recovery

[Issue 283](https://github.com/qubitcdev-code/QBTC/issues/283) covers
full resident opens and audits. A block with at least 32 transactions
can use a private workspace when Go has at least two processors.
The executor still resolves each input in order. At the original check
it copies the owner, the spend digest for that input position and the
complete witness. Later transactions can depend on provisional outputs
within this block. Claims still run in order.

The caller and at most one helper run the existing spend verifier on
disjoint slices when at least 32 inputs are ready. The caller checks
smaller groups alone. The helper has no access to the ledger, journal
buffers or database. Both paths verify every queued input, including
any prefix staged before a later error. All queued checks precede that
error, so an invalid witness takes precedence. Join the helper and
clear the workspace before returning an error, splitting fees, applying
issuance or writing the reconstructed tree. Only a fully verified
block can advance the replay.

The workspace holds up to 128 copies, about 666 KiB per active replay
before allocator overhead. An invalid block can require extra work
on subsequent inputs. Public key expansions can populate the shared
cache in a different order. A cache hit still requires verification
of the exact message and witness. No authorization decision is cached.
Live execution, proposal selection, transaction checks, disk replay,
snapshot recovery and export do not use this workspace.

For a matched comparison against the parent revision, call the
parent A and the candidate B. Run ABBA, then BAAB, at each width.
Report both orders and their pooled medians.
Measure the slowest open in a simultaneous group. Require at least a
10% reduction for a single open. Limit regression to 5% for five
concurrent opens, cumulative allocated bytes, sampled peak RSS and
anonymous memory. Repeat with the guest file pages evicted and apply
the 5% limit to start-to-completion time as well. Keep both results
separate from the live Docker trials.

Run a separate diagnostic followed by two ordinary 30-minute trials
on the same revision, one with each packed journal layout. Keep the
four equal validators and the searchable observer. Apply the original
write, admission, recovery and rolling-minute requirements from
[#249](https://github.com/qubitcdev-code/QBTC/issues/249),
[#250](https://github.com/qubitcdev-code/QBTC/issues/250),
[#251](https://github.com/qubitcdev-code/QBTC/issues/251) and
[#257](https://github.com/qubitcdev-code/QBTC/issues/257). Record
misses even when all payments are confirmed.

## Linux read hints

[Issue 261](https://github.com/qubitcdev-code/QBTC/issues/261) covers
page faults in the full resident scan. On Linux the reader may ask the
kernel to read complete pages inside the current mapped row before
decoding it. Skip partial pages and out-of-range lengths. This hint
neither changes the mapping nor makes any assertion about the bytes.
Always run the same decoder, authorization and audit, including when
the kernel ignores or refuses the request. Keep synchronous scans,
snapshot exports and other operating systems unchanged.

For cold comparisons use private, byte-identical database copies.
Evict only those files from the Linux guest cache and check residency
before every open. Alternate the order with one process, then with
five concurrent processes on five separate copies. Report the span
from first start to last completion, major faults, input blocks and
peak resident memory. The host and virtual disk can still cache data.
Measure the time to resume live consensus separately.

## Reproduction

Run from the repository root with Go 1.25 or newer.

```sh
go test -race -count=1 ./internal/qtree ./internal/qledger
go test -race -cpu=1,2,4 -count=1 -run '^TestReplay(Spend|Checks|Execution|Authorization)' ./internal/qledger
go test -run '^$' -bench '^Benchmark(TrialFullBlock|ForegroundExecution)$' -benchtime=96x -benchmem -count=3 ./internal/qledger
```

The benchmarks use the same 128 signed inputs for proposal selection
and ordinary serial execution. The latter stops at the edit set before
tree application or commit. Neither benchmark measures consensus.

The resident crash tests send `SIGKILL` during replay after the first
verified block of a three-block history. They open the original database
again, check its tip against an uninterrupted run and repeat the last
commit to verify that it cannot charge fees or redeem credits twice.

For the signed comparison, provision one packed resident replica from
verified decisions. Close it and record a SHA-256 digest of the database.
Start a fresh process for each observation and alternate which revision
opens the database first. Time `OpenReplica` including resident index
construction, full replay and the final audit. Check the historical root,
journal chain, signed result commitment and all monetary fields against
the original report. Confirm that the database digest never changes.
Report peak process memory including database mappings and the largest
observed temporary file size separately from cumulative Go allocations.
