# QNR2 tree storage comparison

[Issue 219](https://github.com/qubitcdev-code/QBTC/issues/219) compares
two [node layouts](../protocol/qnr2-tree.md#local-node-keys). Both use
the same bbolt durability settings, encoded nodes, commitments and
application rules. A new database defaults to incoming path prefixes so that
ancestors can change value without moving to unrelated keys on every
edit. Record keys, the permanent transfer ID set and the full execution
journal still grow. A separate [resident index test](qnr2-resident.md)
compares the default with rebuilding derived nodes in memory.

## Reproduction

```sh
go test -count=1 ./internal/qtree ./internal/qledger
go test -race -count=1 ./internal/qtree ./internal/qledger
go test -run '^$' -bench '^BenchmarkLayoutWrites$' -benchtime=32x \
  -count=1 -cpu=1 -benchmem -timeout 30m ./internal/qtree
go test -tags devnet_integration -count=1 -timeout 12m \
  -run '^Test(Compact|Live)QNR2Restart$' ./cmd/qnr2-node
```

The fixed iteration count matters. Each case starts with 1,024 live
coins and the stated number of permanent IDs. Each of 32 synchronous
commits spends 64 coins, adds their replacements and IDs and updates a
shared header. Input generation, database setup and the final independent
audit are outside the timed interval. Only the storage operations are
modeled. No transaction is signed or executed in this benchmark.

The following pairs show **digest / path** per transfer-shaped edit
on an Apple M1 Max with Go 1.25.6, darwin/arm64. Page bytes include
reused pages. Spills and writes are bbolt counters. They cannot measure
device writes or predict a validator's sustained throughput.

| Page size | Initial IDs | Page bytes | Spills | Writes |
| ---: | ---: | ---: | ---: | ---: |
| 4 KiB | 1,024 | 26,584 / 18,712 | 6.474 / 4.553 | 6.505 / 4.584 |
| 4 KiB | 33,000 | 142,032 / 56,962 | 34.57 / 13.83 | 34.60 / 13.86 |
| 4 KiB | 198,000 | 268,646 / 94,164 | 64.99 / 22.66 | 65.02 / 22.69 |
| 16 KiB | 1,024 | 25,856 / 21,360 | 1.562 / 1.288 | 1.594 / 1.319 |
| 16 KiB | 33,000 | 227,608 / 119,320 | 13.88 / 7.267 | 13.91 / 7.298 |
| 16 KiB | 198,000 | 711,168 / 233,864 | 43.36 / 14.24 | 43.39 / 14.27 |

At 198,000 initial IDs, the 4 KiB run took 2.06 / 1.29 ms per edit.
At 1,024 IDs that same run took 0.53 / 0.54 ms. Elapsed time varies
with the host and a smaller tree can see no speedup. Write costs still
increase with the ID set.

## Compatibility

A local two-version test used the previous implementation at
`0e939d4` to produce both a full journal and a restored application.
The updated code extended both and a fresh path-indexed database,
reopened them and produced byte-identical portable exports. The older
reader reopened both updated digest-indexed databases, rejected the
path-indexed one and imported the new portable export. This exercise
covers that snapshot version only. Follow the
[offline recovery procedure](qnr2-snapshot.md#capacity-and-compatibility)
when changing binaries. There is no online conversion.

## Signed replay and cold recovery

An offline comparison used the same archived [sustained
workload](qnr2-sustained.md), 198,000 transfers through height 3,451
and a 16 KiB page size. The table shows changes from the initialized
database through the last decision on the full application. Recovery
used a different database. These measurements include execution and
journal storage. The archive is a local test artifact.

| Full application | Digest | Path | Reduction |
| --- | ---: | ---: | ---: |
| Cumulative page bytes | 97,086,046,208 | 39,862,779,904 | 58.94% |
| Write calls | 5,636,586 | 2,145,602 | 61.93% |
| Spills | 5,629,684 | 2,138,700 | 62.01% |
| Database file growth in bytes | 1,248,477,184 | 1,181,581,312 | 5.36% |

The two layouts produced identical checkpoint files at heights 3,387
and 3,451. The restored application replayed 6,133 transfers across
64 blocks, reopened at heights 3,419 and 3,451 and reproduced the full
export. The test checked five signed successors, execution and results
hashes, balances, fee credits, burns and live supply. The final export
was 7,224,962 bytes with SHA-256
`3a471a45785b6b9ac53804b32d926a584d1f7c219fc9efb8277956230b9f02f6`.

An initial five-minute Docker trial confirmed 33,000 transfers at
109.26 TPS including drain. All four compact validators and the archive
agreed on height 539 before and after a cold restart. Fees totaled
616,000 atoms, including 302,606 credited and 313,394 burned. After
tightening sibling and occupied-slot checks, the separate
[checkpoint rehearsal](qnr2-snapshot.md#reproduction) confirmed 50
transfers and checked a restore from height 3 against height 13. These
local trials do not establish long-term capacity or multi-host behavior.
