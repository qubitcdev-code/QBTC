# QNR2 write pressure in the local throughput profile

## Scope

The four validators and their observer share a disk in the Docker lab. Even
with bounded history, the nodes ingest the same blocks at nearly the same
time. Small LevelDB tables with overlapping key ranges repeatedly merge as
the stores grow. Retained bytes alone miss that work.

Use larger GoLevelDB write buffers only for the live block store and any
enabled transaction index in `qnr2-node start --experimental --throughput`.
Leave the block and index keys, directory locks, checksums, sync calls,
consensus WAL, application journal, read-only startup checks and pruning
rules unchanged. Opening the same home with the default profile must work
in either direction, including after process death. A database open error
must stop startup without retrying with other settings.

| Store | Buffer per active table |
| --- | --- |
| Validator block stores in node order | 20, 24, 28, 32 MiB |
| Observer block store | 32 MiB |
| Each enabled validator transaction index | 24 MiB |
| Observer transaction index | 64 MiB |
| Other stores, commands and profiles | Backend defaults |

Different thresholds reduce the chance that four identical validator
streams flush together. They cannot prevent coincident compactions. The
observer retains its full history and transaction index. Compact validators
still have no transaction index. Only the observer transaction index uses
16 KiB table blocks to group several signed transfers. Larger table blocks
can increase bytes fetched on point reads. Compare search costs with
the [full workload](qnr2-rechecks.md) when changing these settings.

The six tuned stores in the compact-validator lab have a combined target
of 200 MiB per set of active tables, up from 24 MiB. A frozen table can
coexist with its replacement. These targets exclude caches, large batches,
allocator overhead and other memory. A larger active journal can also
increase work on reopen. Measure resident memory and restart time with
the same retention profile before choosing settings for another workload.

## Acceptance

1. Exercise synchronous records and batches across multiple flushes.
   Check both profiles against the same data after clean shutdown and
   forced termination. Cover exclusive opens, path failures, read-only
   startup, late reads during shutdown and the race detector.
2. Replay a fixed signed history through the block and transaction stores.
   Compare database write counters under the original and new settings.
   Separate these diagnostic counters from actual device writes.
3. Repeat the local 30-minute sustained test with four compact validators,
   a searchable observer, a resident index, a packed journal and observer
   WAL cleanup. Keep 220 offers per second, 32 synchronous calls, FIFO,
   the 128-input limit and the 250 ms commit timeout. Compare guest writes
   per confirmed transfer, two-second peaks, I/O pressure, memory and cold
   restart. Include the driver in the guest totals. Report slow intervals
   and unsuccessful attempts separately.
4. Require all 396,000 payments, at least 12,000 confirmations in each
   rolling minute, independent replay and reconciliation of the signed
   history, state, results, balances, supply and fees. Check the observer
   from block one, transaction and height searches and common-height
   agreement before and after a full restart.

This profile does not change the public network or the release packages.

## Observer table output

[Issue 277](https://github.com/qubitcdev-code/QBTC/issues/277) targets
bursts when the searchable observer flushes a frozen memory table or
merges sorted tables on the disk shared by five replicas.

The throughput observer shares a 48 MiB/s budget and a 1 MiB burst
across new sorted table files in its GoLevelDB transaction index.
Block event keys share the same index. Charge bytes before passing them
to the file writer. Keep the original synchronous writes, including
the height batch followed by the transaction batch. Journal recovery,
manifest writes, Sync and Close bypass pacing. No queue stores caller
data. Stop waiting when the host shuts down and still complete each
underlying write or return the original storage failure.

This budget controls bytes sent to table writers. Device writeback can
still cluster and compete with validator commits. Slower compaction can
increase foreground waits if frozen tables accumulate. Keep the regular
and soak profiles, validators, other stores and non-GoLevelDB backends
on their existing paths. Never migrate a home or change a query key.

The pinned database provider opens a path directly. The local adapter
uses the same engine through its public storage API. Its owner must
release iterators before closing the database and must release the
storage lock even on open failure. As before, CometBFT owns the live
index for the lifetime of the node process. Stopping the event bus does
not guarantee that all index consumers have returned.

Run the adapter, interrupted flush and lifecycle tests before comparing
matched workloads. Replay the same signed 204,057-payment prefix across
sixteen buffer flushes and the complete 396,000-payment history, with
and without pacing. Measure peak writes over 1, 2 and 10 seconds,
foreground delay, synchronizations, residual tables and pending work
through shutdown. Reopen with the stock reader and compare the ordered
keyspace, hash and height queries and journal suffix.

On the same source, run a separate instrumented 30-minute diagnostic
and two uninstrumented 30-minute trials, one with the flat packed
journal and one with the per-height packed journal. Apply steps 3
and 4 above to each trial. Verify the last transaction is searchable
before stopping all five processes. Retain incomplete attempts and
report the diagnostic and isolated index results separately.

```sh
go test -race ./internal/qindex ./cmd/qnr2-node
go test -race -tags devnet_integration -run '^TestThroughputProxyLifecycle$' ./cmd/qnr2-node
```
