# QNR2 synchronous admission under load

[Issue 250](https://github.com/qubitcdev-code/QBTC/issues/250) targets
contention on the [local node](qnr2-node.md). A successful
`broadcast_tx_sync` response records admission. Finality still requires
the signed successor and independent [execution checks](qnr2-200.md).

## Isolation

1. Use separate local ABCI connections for consensus, mempool, query and
   snapshot calls. The mempool connection serializes new admissions,
   direct checks and global callbacks. Only the throughput profile can
   [group rechecks](#ordered-rechecks). The initial request callback runs when
   `SetCallback` is called after `CheckTxAsync` releases its lock. Keep
   FIFO for serial submissions. Concurrent broadcasts have no guaranteed
   relative order. Keep the engine's mempool lock through commit and
   rechecking. Never bypass admission with asynchronous submission.
2. Allow a new admission or recheck to read the last committed state
   during proposal selection, proposal validation and block preview.
   Pin the database, committed height, root and exact journal bytes in
   each read transaction. Admissions and direct calls to `CheckTx` have
   independent reads. The only exception to a separate read per entry
   is a bounded local recheck call described below. Apply all next-height
   checks and verify every signature. Never reuse a validation result or
   inspect pending edits.
3. Exclude admission during initialization, durable publication and
   close. Readers must finish before the published tree or its resident
   index can change. Keep admission closed before initialization, after
   a fatal error and after close. A failed commit must never admit a
   spend against uncertain state.
4. At the local node boundary, return a nonzero ABCI code for new
   transactions and rechecks after the application halts or closes.
   CometBFT v0.40.1 panics on a transport error in either mempool path.
   Keep direct ledger errors, the original failure signal and the node
   shutdown result. Propagate unexpected storage and integrity errors.
5. Keep the fixed private observer endpoint, four-second HTTP timeout,
   redirect rejection and one synchronous attempt per payment. Reuse
   HTTP connections with a pool bounded by the same 32-call limit as the
   scheduler. Do not retry an unknown outcome or increase concurrency.

These changes are local to the experiment. FIFO, claim and transfer
rules, signer persistence, storage formats and protocol commitments stay
unchanged.

## Backlog and idle gossip

At 220 one-input payments per second, even a stream of full 128-input
blocks needs an average interval of at most 128/220 seconds (about
582 ms). Outstanding payments also require more rechecks while the
mempool is locked. Separating read-only work cannot fix that backlog.

On all five local `--throughput` nodes, check again for proposals,
parts and votes after 5 ms of idle gossip. Regular and soak nodes keep
the 100 ms idle interval. All three profiles use the default 10 ms
peer flush timer in CometBFT v0.40.1.

The gossip loop can be asleep when work arrives. Once queued, a packet
can also wait for the connection to flush buffered bytes. All channels
on the connection share that writer. Neither timer bounds delivery time.
When comparing the 4 ms and 10 ms peer flush timers, keep idle gossip
at 5 ms on both sides.

More frequent checks can increase CPU use. Shorter block intervals
can also increase writes per transfer. Measure
[signed confirmation](qnr2-confirmation.md) separately from admission.
Keep the 250 ms commit timeout in the throughput profile, all round
deadlines, peer rates, packet sizes, rechecks and existing mempool and
block limits.

## Ordered rechecks

[Issue 275](https://github.com/qubitcdev-code/QBTC/issues/275) covers the
local `--throughput` profile on CometBFT v0.40.1. Its block executor holds
the mempool writer lock across commit and the asynchronous CList update.
Other broadcasts and the next commit must wait for that update. Revisit
these assumptions before changing the engine or the mempool.

1. After committed entries have been removed, read the queue size once.
   Keep serial checks during startup, for queues of at most 32 entries
   and for single requests larger than 256 KiB. Never change the valid
   transaction size or treat a short queue as already checked.
2. For longer queues, copy up to 16 entries into a reusable 256 KiB
   workspace on the mempool connection. Check the two halves on the
   caller and at most one additional goroutine. Join both before
   delivery. A worker with one to eight entries can issue one synchronous
   `RecheckGroup` call on a supporting application. The application checks
   the full pin once for that half and starts a fresh trial for every
   entry. Two conflicting payments can each pass independently. A child
   cannot spend an output created by a sibling. Check every signature
   again. A single entry in the final group still opens its own view
   through the same method. Applications without it use `CheckTx`.
   A missing coin rejects one entry. An authenticated record read that
   returns an error invalidates the shared view and fails the group,
   including any results already computed for that view. Ordinary
   `CheckTx` and proposal selection keep their existing per-entry behavior.
   Never share a read transaction between workers or retain it across
   calls. Release the read lock before callbacks. A writer can wait for
   up to eight trials per reader instead of one.
   CList owns the immutable public bytes. Neither public handles nor
   callbacks can borrow the reusable workspace.
3. Deliver all results on the caller in queue order. Keep the callback
   for the entire pass. The CList callback does not reenter the client.
   Drain the tail on the last request, before Flush. An invalid payment
   rejects only that payment. An unexpected application error, missing
   result or wrong count must stop admission, reject the entire
   unpublished group, complete the handles and signal the node. Report
   the first internal failure in queue order even though CometBFT
   ignores its final Flush error. A whole-call error identifies the
   first slot of that half, not the specific record that failed.
4. On shutdown or application failure, reject remaining work without
   admitting a success from a pending group. Stop the running node,
   wait for any dispatched update through the pool lock and stop the
   proxy before closing the ledger. Release started clients even on a
   node construction or startup error.

Run the race tests and live observer lifecycle checks.

```sh
go test -race ./internal/qrecheck ./internal/qledger ./cmd/qnr2-node
go test -race -tags devnet_integration -run '^TestThroughputProxyLifecycle$' ./cmd/qnr2-node
```

Exercise pending handles, byte limits, direct checks, altered signatures, stale spends,
post-checks, storage errors, interrupted groups and both node roles.
Use the [fixed queue sizes](qnr2-rechecks.md) and report elapsed time,
total CPU time and allocation per check. Compare both journal layouts
on the same uninstrumented build under the acceptance criteria below.
More concurrent verification can increase CPU demand even when the
pool lock is released sooner.

## Measuring commit stalls

[Issue 257](https://github.com/qubitcdev-code/QBTC/issues/257) tracks
the remaining long acknowledgements. Compare time spent acquiring the
observer's mempool read lock with time inside admission. In a separate
diagnostic build, measure the corresponding write lock, application
commit, synchronous database writes and rechecks. Align requests with
their own receipts. Report coverage, scheduling delay, host pressure
and the cost of instrumentation. Time overlap by itself cannot establish
why a call waited. Use the uninstrumented binary for acceptance.

Reduce temporary copies during block encoding. Prepare immutable journal
bytes and the decision fingerprint during private finalization. Preserve
the journal format byte for byte. Check the durable profile, pinned tip,
next height, decision slot and computed root inside the write transaction.
Publish the checkpoint only after the existing synchronous update
succeeds. Exercise plain and packed journals, conflicting requests,
mutation of caller buffers, uncertain commits and reopen. Compare
allocation and latency on the same encoded blocks.

## Reusing resident tree work

[Issue 272](https://github.com/qubitcdev-code/QBTC/issues/272) targets
late acknowledgements while the mempool lock covers the synchronous
commit and rechecks. On a [resident index](qnr2-resident.md), allow
FinalizeBlock to keep its private tree edits for the next Commit.
Do not retain a read transaction or expose the edits to admission.
Bound the plan to 512 final edits, 1 MiB of keys and values and 8,192
authenticated node reads. These limits only select a local optimization.

Before using the plan, check the same index, version, parent root and
immediate successor transaction. Compare every edited key and both
values, including absence versus empty, and every resident node read
during preview, including surviving siblings. On any mismatch, use
ordinary ordered application from the start. Use that same path for
disk indexes and oversized batches. Do not retry after a write error.
Keep the existing root check, synchronous data and metadata writes,
file growth synchronization and publication after commit.

Compare both phases together and the writer separately on identical
edits. Check rollback, reopen, changed inputs, stale plans, corrupt
paths and failures after staging. Under load, compare early and late
admission, signed confirmation, time at capacity, writes, memory and
restart on both packed layouts. Measure lock waits and synchronization
in separate diagnostic runs.

Run the following check with 4 KiB pages, 1,024 live lanes and batches
of 64 synthetic transfers. Each iteration includes the preview and the
synchronous update. The writer metric covers only the latter. This
isolates tree work and excludes signatures, the journal and consensus.

```sh
go test -run '^$' -bench '^BenchmarkResidentCommit$' -benchtime=64x \
  -count=3 -cpu=1 -benchmem -timeout 20m ./internal/qtree
```

## Sequential writes in packed resident applications

ABCI decisions and the parent directory of a
[per-height journal](qnr2-packed-journal.md) append increasing height
keys. Let bbolt fill the left page on a split in these two buckets.
Set the hint only inside the writer. Keep the default split policy
for the mixed coin and ID records, flat envelopes and child rows.
Leave all keys, values, readers and synchronization barriers unchanged.

For an ABCI application with a resident index and a packed journal,
use a 32 MiB file growth increment in place of bbolt's 16 MiB default.
Apply it on open before handing the writer to the caller. Every actual
extension still truncates and synchronizes the file on Linux. The
larger increment can leave up to about 32 MiB of spare logical length
per file and can reach a filesystem limit sooner. Account for that
space in sizing and backups. Existing files can reopen with either
setting. Other storage profiles and direct Store opens retain the
default.

Compare the same increasing keys with both policies on 4 KiB pages.
Count the directory pages separately from child data, then compare
dirty bytes and writes over equal ranges including a depth transition.
Check rollback, reopen and switching writers in both directions.
Do not extrapolate directory savings to all device traffic.
Compare file extensions on identical packed streams separately. Hold
page sizes and split policy fixed and check the same logical high water,
number of dirty pages and write calls at each height. A single write
can span multiple pages. Report extra file length separately from
bytes written and check data and metadata synchronization per commit.

## Acceptance

- Hold a read-only proposal open through the real local ABCI client.
  Require admission to complete before releasing the proposal. Check
  serial callback order, invalid signatures, stale inputs and rechecks.
- Halt or close each node profile after commit and before mempool update.
  Require recheck to evict a pending valid spend and a new broadcast to
  return a rejection without panicking. Verify direct ledger errors.
- Exercise pending and committed views, exclusive publication, conflicting
  finalization, failed commit, damaged pins and shutdown. Use both disk
  and resident trees. Run the package tests with the Go race detector.
- Exercise connection reuse and the scheduler's 33rd request. Require
  exactly one request per payment, including uncertain outcomes.
- Check both idle intervals on the same host. Compare full blocks,
  peak unconfirmed payments, guest writes, CPU and cold recovery.
  Keep any interrupted schedules separate from completed trials.
- Run the [200 TPS profile](qnr2-200.md) with the existing 128-input limit
  and 220 offers per second. Confirm 396,000 distinct payments, check
  every rolling minute and drain, replay the signed history, reconcile
  accounting and verify the cold restart.

Compare identical workload parameters. Measure the time from actual send
to synchronous acknowledgement at p50, p95, p99 and maximum. Count active
requests over half-open intervals `[SentUS, AckUS)`, returning a slot at
the end before assigning it to another send. Report peak occupancy,
time spent at 32, sends at least 100 ms late, confirmation latency and
drain. Require reduced tail latency or saturation in addition to the
deterministic contention test. Report variability and any remaining
stalls. A single host cannot establish public-network performance.
