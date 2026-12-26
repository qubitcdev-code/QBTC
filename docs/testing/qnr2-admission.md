# QNR2 synchronous admission under load

[Issue 250](https://github.com/qubitcdev-code/QBTC/issues/250) targets
contention on the [local node](qnr2-node.md). A successful
`broadcast_tx_sync` response records admission. Finality still requires
the signed successor and independent [execution checks](qnr2-200.md).

## Isolation

1. Use separate local ABCI connections for consensus, mempool, query and
   snapshot calls. The mempool connection serializes application calls
   and the global callback. The initial request callback runs when
   `SetCallback` is called after `CheckTxAsync` releases its lock. Keep
   FIFO for serial submissions. Concurrent broadcasts have no guaranteed
   relative order. Keep the engine's mempool lock through commit and
   rechecking. Never bypass admission with asynchronous submission.
2. Allow a new admission or recheck to read the last committed state
   during proposal selection, proposal validation and block preview.
   Pin the database, committed height, root and exact journal bytes in
   each read transaction. Apply all next-height checks and verify every
   signature. Never reuse a validation result or inspect pending edits.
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
