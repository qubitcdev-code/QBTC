# QNR2 admission with pending transactions

[Issue 255](https://github.com/qubitcdev-code/QBTC/issues/255) follows
the [synchronous admission trials](qnr2-admission.md). Two integrated
attempts stopped after 226,897 and 237,254 admissions. The next input
did not have a confirmed parent by its scheduled reuse. Neither attempt
qualifies as a sustained run.

## Required behavior

1. Keep the same strict wire parser, size and count checks, condition
   checks, body bytes and input order. The ordinary transaction decoder
   must continue to return an independent copy. A caller can supply
   private storage for a single spend. No decoded object may outlive
   that storage or be shared across concurrent calls.
2. Check each new or pending transaction against a pinned committed
   view. Verify every signature and enforce height, amount, ownership,
   duplicate, fee and input rules on every attempt. Do not retain
   validation outcomes, witnesses or database views between calls.
   For [local grouped rechecks](qnr2-admission.md#ordered-rechecks),
   one call covers at most eight independent trials on one read
   transaction. No trial can observe a sibling's edits.
3. Try each proposal candidate in isolation. Read its own edits first,
   followed by earlier accepted edits and the committed view. Publish
   its edits to the proposal only on success. A rejection must leave the
   prior proposal, claim slots, live value and remaining budgets intact.
4. Retain the full searchable observer, synchronous writes, directory
   locks and existing database formats. Test both clean and interrupted
   reopen in both directions if the observer settings change.

## Acceptance

- Compare both decoding paths on valid single and multiple inputs,
  boundary lengths, invalid conditions and changed authorizations.
  Exercise reused storage, independent ordinary decodes and races.
- Exercise chained spends, duplicate inputs, claim conflicts, errors
  after tentative writes and next-height rechecks. Measure allocations
  and latency with 32, 128, 512, 1,024 and 1,536 pending transactions.
  Preserve the exact pending sequence and compare the eventual ledger
  with independent signed execution.
- Replay the same 396,000 signed transfers through the observer index
  for any tuning. Include logical database writes, stalls and costs to
  readers. Report whole-guest writes and CPU separately.
- Run the [200 TPS acceptance test](qnr2-200.md) on a fresh local
  network. Retain FIFO, 2,048 lanes, 32 synchronous submissions,
  220 offers per second, the 128-input limit and 250 ms commit timeout.
  Check every rolling minute, drain, signed successors, ordered replay,
  all five replicas, fees, balances and cold restart. Keep failed trials
  separate. Report time at capacity, tail latency and resource costs.

## Observer tradeoff

The local throughput observer uses a 64 MiB write buffer and 16 KiB
table blocks for the shared transaction and block event database. Other
stores keep their existing sizes. This adds 40 MiB per active table on
one node. A frozen table can coexist with a new active table.

In two passes over a fixed 396,000-transfer history, the CometBFT
transaction index alone wrote about 10,575 MiB per pass, down from
12,458–12,574 MiB with a 24 MiB buffer and default table blocks.
The replay used a temporary memory filesystem, synchronous batches and
the same 2,048 point lookups. Mean bytes read per lookup went from
27–36 KiB to 24 KiB. A 64 MiB buffer with default blocks read only
about 12 KiB per lookup but wrote about 11,380 MiB per pass.

These are database counters for the transaction path. They exclude
block events, the application, other stores and physical device traffic.
Recheck both read and write costs for search-heavy workloads.

## Allocation during admission and rechecks

[Issue 272](https://github.com/qubitcdev-code/QBTC/issues/272) tracks slow
acknowledgements late in sustained runs. The first full run with the
four-way public key lookup admitted 396,000 payments. It recorded 226
acknowledgements of at least 100 ms in the first half and 2,334 in the
second half. Separate memory allocation from storage waits and queue depth.

- Encode and read the existing 16-byte little-endian atomic amounts
  directly. Preserve the 57-byte coin representation, the monetary bound,
  zero-value rules and every byte covered by signatures or state roots.
- In one read-only transaction, a resident reader may reuse its records
  bucket and stored root. Before each lookup, check its transaction,
  version and resident root. Authenticate the requested path including
  absence, return a private value and discard the reader at the end of
  the transaction. Keep independent views for separate application
  calls, including the two halves of a local recheck group.
  Writes and nonresident indexes use the existing lookup path.
- Check equal results against the decimal conversion, boundary values,
  explicit coin bytes, corrupt records and paths, stale and closed views,
  overlapping readers and staged writes. Preserve signature verification,
  journal pinning, FIFO order, the two database syncs and commit exclusion.
- Measure allocation and time separately on the same ordered signed
  inputs. Use a fixed committed tip with 32 through 1,536 pending spends.
  Distinguish these measurements from end-to-end acknowledgements.
  Report both slow and fast cases, including collisions.
- Compare early and late lock holds, pending counts, time in admission,
  rechecks, synchronization, device demand and host pressure in a separate
  diagnostic. Group samples by time only when the clocks permit it.
  Use uninstrumented binaries for both full storage trials. Apply the
  [original admission criteria](qnr2-admission.md#acceptance) and retain
  each unsuccessful attempt.
