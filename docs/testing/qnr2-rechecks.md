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
