# QNR2 resident index experiment

[Issue 226](https://github.com/qubitcdev-code/QBTC/issues/226) |
[Storage rules](../protocol/qnr2-tree.md#resident-nodes) |
[Disk indexes](qnr2-storage.md)

## Selection and recovery

On a new disposable network, add `--resident-index` to
[`qnr2-node init`](qnr2-node.md#provision-and-launch). This setting
applies to the four validators and their observer. Start reads the local
database marker. The default fresh database keeps its path index on disk.
Neither setting changes the network ID, consensus, transfers, fees,
signatures or wallet proofs.

Only the derived tree nodes move to memory. The header, all permanent
IDs, live coins, root, execution journal and ABCI decisions still persist
synchronously. A restart reconstructs every node and replays the journal.
For unpinned full histories, [resident recovery](qnr2-resident-recovery.md)
uses a separate memory tree for replay. Snapshots and exports keep the
temporary database.
The memory footprint grows with historical IDs even with a fixed number
of live coins. Budget for two indexes, the independent audit, host page
caches and the consensus process during recovery. Stop using this profile
if that growth exceeds the host's budget.

To change layouts, follow the [offline snapshot procedure](qnr2-snapshot.md#capacity-and-compatibility).
Every portable restore creates a fresh disk-backed index. It needs an
independently trusted snapshot digest and the matching engine history.
Never substitute a database file under a live node or rewind signing state.
If no compatible snapshot fits, retain the original intact database and
compatible software. A new local experiment can start at a fresh genesis.

## Reproduction

Run the [component tests](qnr2-storage.md#reproduction) with the same
32 iterations per case. To compare disk and resident modes, run the
following command at the repository root.

```sh
go test -run '^$' \
  -bench '^BenchmarkLayoutWrites$/^page=(4096|16384)$/^ids=(1024|33000|198000)$/^(paths|resident)$' \
  -benchtime=32x -count=1 -cpu=1 -benchmem -timeout 25m ./internal/qtree
go test -tags devnet_integration -count=1 -timeout 12m \
  -run '^Test(Compact|Resident)QNR2Restart$' ./cmd/qnr2-node
```

Follow the [Docker instructions](qnr2-sustained.md#docker-reproduction)
to prepare the two Linux binaries and scripts. Use a fresh evidence
directory and an isolated network for each run. Keep the manifest
SHA-256 printed by the coordinator separately and verify it before replay.
Omit `--resident-index` from both Python commands for the disk control.

```sh
python3 -B qnr2_concurrent.py --node ./node --load ./load --sustain \
  --seconds 300 --compact-validators --cold-restart --resident-index \
  --evidence ./resident-300
./load verify-sustain ./resident-300 300
python3 -B check_qnr2_sustained.py --seconds 300 --compact-validators \
  --cold-restart --resident-index ./resident-300
```

The sustained driver uses the requested profile for its live replay.
`verify-sustain` independently rebuilds the signed history on the default
disk index. Use `replica-resident` on each stopped resident application
and `replica` on disk-backed applications. The controller checks the
actual layout before and after restart. It records the selection in the
receipts metadata, events, resource report and summary. Only resident runs
set `resident_index` to true. An uninitialized store or missing decision
index cannot serve as an application replica.

## Component measurements

The following pairs are disk path / resident. Each operation applied
64 transfer-shaped edits to a fixed live set of 1,024 coins on an Apple
M1 Max with Go 1.25.6. Timing covers synchronous storage operations.
Heap figures show process-wide live Go heap after garbage collection.
They include other live Go objects and exclude database mappings and host
page caches. These are single observations with other host activity.
The signed replay below measures the complete application separately.

| Page | Initial IDs | Page bytes per edit | Writes per edit | Time per edit (ms) | Live Go heap (MiB) |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 4 KiB | 1,024 | 18,712 / 5,406 | 4.584 / 1.335 | 0.320 / 0.258 | 1.53 / 2.73 |
| 4 KiB | 33,000 | 56,962 / 8,052 | 13.860 / 1.981 | 0.639 / 0.334 | 4.01 / 18.66 |
| 4 KiB | 198,000 | 94,164 / 10,320 | 22.690 / 2.473 | 0.994 / 0.353 | 6.97 / 75.39 |
| 16 KiB | 1,024 | 21,360 / 6,712 | 1.319 / 0.425 | 0.287 / 0.200 | 1.78 / 2.82 |
| 16 KiB | 33,000 | 119,320 / 17,752 | 7.298 / 1.099 | 0.588 / 0.289 | 7.59 / 19.23 |
| 16 KiB | 198,000 | 233,864 / 21,248 | 14.270 / 1.312 | 1.033 / 0.335 | 14.98 / 74.53 |

At 198,000 initial IDs the timed edits fit in already allocated space
in both files. Page allocation includes reused pages. Write counts
come from bbolt, so neither measure describes physical flash wear.

## Signed history and compatibility

The [same signed history](qnr2-storage.md#signed-replay-and-cold-recovery)
replayed 198,000 transfers through height 3,451 on 16 KiB pages. The
portable checkpoints at heights 3,387 and 3,451 matched the previous
exports byte for byte. The restored path index replayed 6,133 transfers
over 64 blocks, reopened halfway and at the end, and reproduced the
original balances, fee counters, execution commitments and snapshot.
Both resident rehearsals gave the same page and write counters. File
growth varied slightly. The table uses the final rehearsal.

| Cumulative change | Path | Resident | Reduction |
| --- | ---: | ---: | ---: |
| Allocated page bytes | 39,862,779,904 | 8,958,492,672 | 77.53% |
| Write calls | 2,145,602 | 259,354 | 87.91% |
| Spills | 2,138,700 | 252,452 | 88.20% |
| Database bytes | 1,181,581,312 | 1,104,576,512 | 6.52% |

A separate round trip used the reader preceding this change. It made
a full and a restored path-indexed application. The updated reader
extended both alongside a resident store and exported identical
checkpoints. The earlier reader rejected the resident database without
changing it, reopened both original stores and accepted the new portable
checkpoint. This comparison covers the tested versions only.

## Five-minute network comparison

Each row below comes from a complete run on the same Linux ARM64
guest with six virtual CPUs and 12 GiB of memory. Each fresh network
had four equal compact validators and one non-signing archival observer.
The two profiles used identical binaries and scripts, including the
proposed [long-run driver](https://github.com/qubitcdev-code/QBTC/issues/220).
Both used FIFO, 1,024 lanes, a 250 ms commit timeout, at most 32 RPCs
and 110 scheduled transfers per second.

| Observation | Disk paths | Resident |
| --- | ---: | ---: |
| Confirmed transfers | 33,000 | 33,000 |
| Confirmed within the offer window | 32,874 | 32,866 |
| Confirmations per second including drain | 109.634 | 109.655 |
| Minimum confirmations in any full 60 seconds | 6,432 | 6,436 |
| Confirmation p50 / p95 / p99 (ms) | 1,079 / 1,702 / 2,251 | 969 / 1,235 / 1,541 |
| Whole guest write rate (MiB/s) | 74.35 | 51.27 |
| Whole guest CPU busy / I/O wait | 28.29% / 7.64% | 21.10% / 2.90% |
| Five-node average CPU, one core = 100% | 132.12% | 84.21% |
| Five-node peak sampled RSS (MiB) | 1,132.08 | 1,077.45 |
| Five-node data growth (bytes) | 3,651,186,688 | 3,482,865,664 |
| Cold restart to observed progress (s) | 13.90 | 9.87 |
| Common execution height | 611 | 670 |
| Fee credits / burns (atoms) | 306,566 / 309,434 | 308,000 / 308,000 |

The signed histories, receipts and all five ledgers agreed within each
run before and after a full cold restart. Both runs paid 616,000 atoms
and produced the same four wallet balances. The
[per-block split](../protocol/qnr2-income.md#transition) depends on the
previous commit included in each block. Different eligible votes can
change the credit and burn totals even with the same transfer schedule.

Node figures use 99 samples per run, including the boundary samples.
The RSS figure is the largest sum at any one sample. Guest figures
use one-second Linux counters nearest each minute boundary and average
the five rates. Count 512 bytes per sector written on the whole work
device. CPU busy excludes idle and I/O wait. This includes the live
driver, filesystem activity and unrelated guest processes.

The completed resident run observed 31.05% less guest write traffic per
second. Each run used a separate genesis. Host activity, caching and
block timing varied. These short observations cannot isolate the effect
of the index or predict its long-term RAM use. The heap measurement
above shows the cost of keeping permanent ID paths in memory.

One earlier resident attempt stopped after 105.639 seconds. It admitted
11,500 transfers and observed 10,484 confirmations. The next scheduled
spend lacked a confirmed input. The slowest observed minute contained
5,565 confirmations. The driver stopped without waiting or resubmitting.
That attempt remains incomplete and contributes no data to either
completed run. Keep the index opt-in and evaluate the two-hour workload
separately.
