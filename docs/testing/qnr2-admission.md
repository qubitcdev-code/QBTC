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

In the local `--throughput` profile, poll for pending proposals, parts
and votes after 20 ms of idle gossip instead of the default 100 ms.
This is a retry interval when a peer has nothing to send. More frequent
wakeups may increase CPU use, and shorter blocks can cost more storage
per transfer. Keep the 250 ms commit timeout, all round deadlines,
peer rate limits, rechecks and the existing mempool and block limits.
Leave the regular and soak profiles at the engine defaults.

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
