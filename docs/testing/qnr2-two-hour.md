# Two-hour QNR2 confirmation test

[Issue 220](https://github.com/qubitcdev-code/QBTC/issues/220) adds an
explicit 7,200-second profile to the [sustained test](qnr2-sustained.md).
Keep the existing 30, 300 and 1,800 second profiles and their thresholds.
This is an isolated test with no change to consensus, transfer formats,
signatures, fees, pruning or public-network operation.

## Acceptance

1. Start from a fresh manifest on a single internal Docker bridge. Run
   four equal compact validators and one non-signing archival observer.
   Use FIFO, 250 ms commit timeout, 1,024 grants and at most 32 concurrent
   broadcast calls. Keep the clock running from the first scheduled offer.
   Include initial latency, the full offer window, the drain and the final
   worker join. Do not skip warm-up, pause for an input, resend, replace a
   transaction or concatenate attempts.
2. Offer all 792,000 transfers during the fixed two hours at 110 per
   second. Require admission and verified execution exactly once for
   each. Acknowledgement can follow inclusion. Count confirmation only
   after checking the next signed block's AppHash and LastResultsHash.
   Require the parent confirmation before sending a dependent payment.
   Match all transaction bodies, predecessor outpoints, fee classes and
   balances in execution order. Reject claims. The 8, 16 and 32 atom fees
   total 14,784,000 atoms. Reconcile all credits, burns, subsidies, live
   balances and supply.
3. Require at least 6,000 confirmations in each of 120 fixed minutes and
   **every** complete rolling 60-second interval within the offer window.
   Count half-open intervals using integer microseconds, including
   intervals crossing the 30-minute mark. Require at least 100 confirmed
   TPS including drain. Retain the existing driver drain and RPC timeouts.
   The receipt deadline remains 180 seconds beyond the offer window.
   Reject any late send, missing receipt, unknown response, overrun or
   schedule violation. Report all fixed minutes, the exact rolling
   minimum, peak backlog, completion after the deadline and latencies
   overall and by fee. Use `--diagnostics` to see all 24 five-minute
   periods and shorter windows.
4. Preserve the manifest digest printed by the coordinator before the
   first offer separately from the evidence directory. Require that pin
   during independent signed replay and receipt checks. Replay the entire
   archive offline, require the same report bytes and five matching signed
   successors, then reopen all five durable ledgers at the common execution
   height. Cold restart the same five stopped nodes, advance all of them
   at least three blocks past the highest stopped tip and repeat the
   durable checks. Require clean exits, compact validator history,
   unchanged retained WAL segments and a complete observer archive.
5. Use a new evidence directory for every attempt. Check the run marker,
   profile, completeness, sampling timeline and manifest before accepting
   a result. Failed runs remain incomplete even if all payments appear
   in the archive. Keep available public files and driver errors with
   the corresponding attempt. Never include private keys or node homes. Treat
   timings, resources and status as local observations. Signatures
   authenticate the archived decisions and execution commitments.
   Require the four distinct public keys in the ready event to match
   the pinned manifest. Node directory order may differ from voting order.

With the [resident index](qnr2-resident.md), the five application
replicas and the live replay use the same selected profile. The
independent signed replay keeps its disk index. Every replica needs
all ABCI decisions for its retained application journal.

During a long restart, the compact block store can advance past the
entire previous retention window. First check that the restarted
observer still contains every hash from its previous archive. Then
compare each compact range against that same uninterrupted observer
history up to their common tip. Require a nonempty intersection with
each validator, agreement on every other overlapping height, retained
WAL continuity and the original signed execution root in all ten
ledger audits. The extra local heights do not extend the signed proof.

## Operational limits

These are admission and stop thresholds for this test. Actual use depends
on the host, disk and software. Check the physical host's free space as
well as any sparse guest disk. Use separate disk-backed work and Docker
storage paths. Reserve at least 80 GiB free on each and at least 4 GiB
of guest MemAvailable at launch. Stop below 6 GiB free on either path or
1 GiB of available memory. Check during collection, replay and restart.
No active node directory may be reused.

Sample node CPU, RSS, logs and data sizes about every three seconds.
Require at least 720 samples inside the offer period and no gaps over
45 seconds, including the boundaries. Align the monotonic controller
timeline to the driver's UTC start marker within five seconds, once.
Report the work disk's Linux read and write sector deltas and guest
I/O stall time from `/proc/diskstats` and `/proc/pressure/io`.
Use the guest disk containing the work partition. Counters include
other activity in the guest, including replay. Repeated writes count
again. The figures do not measure physical host flash wear. Reject
missing, regressing or mixed-device counters.

| Phase | Limit in seconds |
| --- | ---: |
| Driver launch through collection of signed successors | 7,560 |
| Driver audit after collection | 3,600 |
| Each offline container check | 7,200 |
| Cold start through observed progress | 7,200 |

These operational timeouts do not extend the performance interval.
Validate the stopped ledgers sequentially. Stream signed block records,
limit each line to 16 MiB and bound receipt lines to 1,024 bytes. Allow
up to 12 GiB for the signed block archive. Retain at most one receipt
per scheduled transfer plus one overflow check, with bounded per-lane
state and block identifiers. Recheck the independent pin on each replay.

## Reproduction

Follow the [guest setup](qnr2-sustained.md#docker-reproduction) for
the shorter test with the larger reserves above. Build all binaries
and copy the scripts from the same revision. Include
`inspect_qnr2_interruption.py` to inspect a stopped attempt.
The example uses the optional resident profile.
For a disk control remove `--resident-index` from both Python commands.
Leave the Go verification command unchanged. Record the printed manifest
SHA-256 outside the driver mount. All three commands below must succeed.
Supply the separately recorded digest as `PIN`. The final Python
command checks the receipts, local storage and observations after the
Go command authenticates the signed decisions. Compare the final result
without its `diagnostics` field to `summary.json`.

```sh
python3 -B qnr2_concurrent.py --node ./node --load ./load --sustain \
  --seconds 7200 --compact-validators --cold-restart --resident-index \
  --evidence ./sustained-7200
./load verify-sustain ./sustained-7200 7200 "$PIN"
python3 -B check_qnr2_sustained.py --seconds 7200 --manifest-pin "$PIN" \
  --compact-validators --cold-restart --resident-index --diagnostics ./sustained-7200
```

For a failed run with saved receipts, use
`python3 -B inspect_qnr2_interruption.py --seconds 7200 --manifest-pin "$PIN" --resident-index ./sustained-7200`.
Omit `--resident-index` if the interrupted driver used the disk profile.
The [interruption report](qnr2-interruption.md) never certifies a pass.
Do not infer the outcome of transactions with missing observations.

## Regression checks

```sh
go test -count=1 ./cmd/qnr2-load
python3 -B -m unittest discover -s scripts/testnet-docker -p 'test_*qnr2*.py'
```

Check duration selection, independent pins, exact transfer counts,
fee rotation at the last partial generation, receipt sizes, admission
and scheduler boundaries, the final rolling minute, 24 latency groups,
guest counter resets, resource margins and timeouts. Rehearse failure
before publication, mismatched evidence and cold restart with the mock
controller before allocating a fresh guest. Simulations alone cannot
establish live throughput.

## Measured two-hour run

An isolated Linux ARM64 guest with six virtual CPUs and 12 GiB of
memory ran four compact validators and one archival observer on one
Apple Silicon host. This run selected the resident index. The transfer
driver and the live verifier shared the guest with the five nodes.

All 792,000 scheduled transfers were admitted, included and confirmed
once. Signed successors confirmed 791,883 of them within the fixed
window. At the deadline 64 still awaited inclusion and 53 awaited a
successor. All 117 finished during a 1.073168 s drain. Including the
drain, the run sustained **109.984 confirmed TPS**. Peak outstanding
work was 364 transfers with at most 32 concurrent calls.

The 120 aligned minutes each confirmed between 6,484 and 6,666
transfers. The lowest rolling minute, from 2,187.408412 s through
2,247.408412 s with the upper endpoint excluded, confirmed 6,351
transfers. The checks use a 60-second threshold. Shorter windows
show batching, including two aligned seconds with no confirmations.

| Window in seconds | Lowest rolling count | Lowest rolling TPS | Aligned below 100 TPS |
| ---: | ---: | ---: | ---: |
| 1 | 0 | 0.000 | 2,651 of 7,200 |
| 5 | 295 | 59.000 | 35 of 1,440 |
| 10 | 867 | 86.700 | 5 of 720 |
| 15 | 1,372 | 91.467 | 0 of 480 |
| 30 | 3,047 | 101.567 | 0 of 240 |
| 60 | 6,351 | 105.850 | 0 of 120 |

### Confirmation latency

These percentiles include the drain. Each fee class had 264,000
transfers. All times below are in milliseconds.

| Fee in atoms | Count | p50 | p95 | p99 | Maximum |
| --- | ---: | ---: | ---: | ---: | ---: |
| 8 | 264,000 | 988.278 | 1,270.374 | 1,527.363 | 3,283.024 |
| 16 | 264,000 | 987.979 | 1,270.460 | 1,528.556 | 3,300.779 |
| 32 | 264,000 | 987.987 | 1,270.029 | 1,527.366 | 3,292.011 |
| all | 792,000 | 988.063 | 1,270.325 | 1,527.790 | 3,300.779 |

Each row below groups by confirmation time and excludes the drain.
The last four columns give p95 in milliseconds. Each distribution
is measured separately.

| Minutes | Confirmed | RPC ack | Inclusion | Successor wait | Confirmation |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 0-5 | 32,872 | 2.6 | 807.6 | 525.2 | 1,254.2 |
| 5-10 | 33,009 | 6.2 | 906.9 | 533.9 | 1,388.4 |
| 10-15 | 32,994 | 6.9 | 840.5 | 532.2 | 1,280.9 |
| 15-20 | 33,010 | 4.6 | 813.8 | 527.2 | 1,255.7 |
| 20-25 | 33,015 | 5.1 | 794.9 | 524.4 | 1,225.0 |
| 25-30 | 32,964 | 7.7 | 840.4 | 527.3 | 1,278.8 |
| 30-35 | 33,012 | 9.3 | 867.9 | 527.3 | 1,317.8 |
| 35-40 | 33,033 | 11.2 | 926.7 | 528.1 | 1,380.5 |
| 40-45 | 32,991 | 21.6 | 1,178.0 | 558.9 | 1,659.0 |
| 45-50 | 32,962 | 6.0 | 822.1 | 523.9 | 1,260.0 |
| 50-55 | 33,028 | 6.2 | 835.5 | 524.1 | 1,274.6 |
| 55-60 | 33,002 | 5.8 | 778.2 | 522.1 | 1,188.7 |
| 60-65 | 33,005 | 7.4 | 845.4 | 523.0 | 1,285.8 |
| 65-70 | 33,007 | 4.7 | 790.8 | 522.5 | 1,203.9 |
| 70-75 | 32,975 | 5.6 | 805.9 | 523.4 | 1,234.5 |
| 75-80 | 33,026 | 8.8 | 832.8 | 523.6 | 1,261.8 |
| 80-85 | 33,017 | 9.3 | 876.9 | 524.1 | 1,328.6 |
| 85-90 | 32,993 | 5.3 | 813.5 | 523.2 | 1,234.1 |
| 90-95 | 32,969 | 5.7 | 783.1 | 523.0 | 1,197.5 |
| 95-100 | 33,031 | 11.8 | 828.5 | 523.6 | 1,245.4 |
| 100-105 | 32,999 | 17.8 | 868.8 | 525.2 | 1,279.0 |
| 105-110 | 32,987 | 15.4 | 838.3 | 523.6 | 1,237.6 |
| 110-115 | 32,984 | 11.4 | 817.2 | 523.1 | 1,227.0 |
| 115-120 | 32,998 | 9.8 | 798.0 | 522.8 | 1,203.4 |

### Execution and recovery

Independent Linux and macOS verification reproduced the full report
byte for byte, with the same signed successor from all five nodes.
All five journals matched at execution height 15,656 before and after
the cold restart. The following identifiers refer to that execution.

| Identifier | Value |
| --- | --- |
| Manifest SHA-256 | `9e5b8dcad6ed7974fe1cd9a902df5139c969a2bb43c5e252b636cf54393f6709` |
| AppHash | `132952b898e85c66bf1c2ea07998339b5e801872d68f4be4489c5e87caeee1a3` |
| LastResultsHash | `cc264dd3077767a0fa6f81bd5fd41aaa62a95ec765dcbdee8310fe0c95fe9614` |
| Successor block hash | `1d0eefdb3802b7aebe05dfd9daf3cad046009094f5228e9d88f86471a67c625b` |

The four live balances below total 99,999,999,999,985,216,000 atoms.
Of 14,784,000 atoms paid, 7,386,556 were credited and
7,397,444 burned. In 39 of 15,647 fee-bearing blocks,
three of four voting slots were eligible. The omitted shares accounted
for 5,444 atoms of the burn. There were no claims. Fees and rewards
remain separate from live outputs. All entries are in atomic units
and follow manifest order.

| Slot | Live balance | Fee credits | Security rewards |
| ---: | ---: | ---: | ---: |
| 0 | 14,550,781,249,997,847,248 | 1,846,521 | 3,415,752,503,680,986,946 |
| 1 | 18,749,999,999,997,232,128 | 1,847,095 | 3,416,227,838,012,142,107 |
| 2 | 33,398,437,499,995,060,320 | 1,847,649 | 3,417,653,841,005,607,590 |
| 3 | 33,300,781,249,995,076,304 | 1,845,291 | 3,413,375,832,025,211,141 |

The highest stopped tip was 15,667. All five nodes reached
height 15,670 within 425.621 s of the cold restart.
The recovery check includes the original execution even after
more blocks were proposed. Later tips do not replace the independently
verified execution height.

### Resource observations

There were 2,334 node samples including the boundary observations.
One fully occupied virtual CPU represents 100%. The node means
sum to 96.2%. The peak sum of RSS at a single sample was 4.47 GiB.
The nodes added 34.45 GiB in their homes and 0 bytes in
text logs. Data growth includes the application and engine history.
Retained blocks below refer to the stopped stores after recovery.

| Node | Mean CPU % | Peak RSS MiB | Growth GiB | Log growth in bytes | Retained blocks |
| --- | ---: | ---: | ---: | ---: | ---: |
| V0 | 17.9 | 896.9 | 5.287 | 0 | 70 |
| V1 | 17.9 | 899.8 | 5.279 | 0 | 70 |
| V2 | 17.8 | 912.4 | 5.283 | 0 | 70 |
| V3 | 17.9 | 899.6 | 5.284 | 0 | 70 |
| Archive | 24.6 | 970.6 | 13.317 | 0 | 15,670 |

Across the four validators, allocated consensus WAL space changed
from 4,072.71 MiB before restart to 72.17 MiB after restart.
A separate one-second guest sample series covering the offer period
measured 71.42 MiB/s written to the virtual work device,
23.57% busy CPU and 5.20% I/O wait across the guest.
These aggregate figures include the driver. They cannot measure
physical SSD wear. Through the final audit, the controller measured
at least 40.57 GiB of free space and 4.71 GiB of available guest
memory. The separate one-second series recorded a low of
4.70 GiB during the cold restart.

### Separate interrupted attempt

An earlier disk-indexed trial stopped after 840.753861 s. The driver
admitted 92,244 transfers and observed 91,476 inclusions and 91,348
confirmations. Another 128 had inclusion only and 768 had no observed
inclusion. The first unsent transfer, index 92,244 in lane 84, required
the confirmation of index 91,220. That observation arrived 272,428
microseconds after the scheduled reuse time. The slowest observed
minute had 5,662 confirmations. This is an incomplete attempt with
896 unresolved outcomes. No receipts were reused.

Host activity, device pressure and block timing varied. This single
successful local run cannot establish a causal improvement from the
index, sustained performance on independent hosts or indefinite
operation. The permanent ID set, journal and archival history grow
with usage. See the [short paired trials](qnr2-resident.md) and
[portable checkpoint limits](qnr2-snapshot.md).
