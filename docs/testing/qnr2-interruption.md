# Inspect an interrupted QNR2 run

[Issue 217](https://github.com/qubitcdev-code/QBTC/issues/217) covers
local diagnosis of the [1,800-second profile](qnr2-sustained.md).
Keep every attempt separate. The original workload, its deadlines and
all acceptance checks remain in force.

From `scripts/testnet-docker`, use the digest printed by the coordinator
before the first offer. Keep that digest outside the evidence directory.

```sh
python3 -B inspect_qnr2_interruption.py --manifest-pin "$PIN" ./interrupted
```

The default duration is 1,800 seconds. For the
[two-hour profile](qnr2-two-hour.md), add `--seconds 7200`. This requires
the two-hour duration in both metadata records and all 792,000 slots.
The first incomplete slot and every rolling minute are measured from
the same original start. Never interpret a partial two-hour archive as a
passing thirty-minute run.

The command reads local files and writes one JSON object to standard
output. Exit 0 means the inspection ran. The report always has
`outcome: incomplete`, `accepted: false` and `signed_replay: false`.
Missing, malformed or passing evidence must produce an error and no
report. Never use this command as an acceptance check. Keep the driver
error, original files and pin together with the diagnosis.

## Requirements and tests

1. Require the incomplete marker, the expected FIFO profile in the ready
   event, the separately pinned 1,024-grant manifest, the 110 per second
   schedule and every receipt slot, including unsent slots (198,000 at
   the default duration). A hard
   stop before the driver writes receipts may leave too little to inspect.
   Only the first event is checked. Later resource and restart events
   are outside this report.
2. Check the contiguous sent prefix, integer clocks, identifiers, fee
   schedule, lane dependencies, the 128-input block limit and inclusion
   before confirmation. No more than 32 send-to-response intervals can
   overlap. Count them as half-open at microsecond resolution.
   A prepared but unsent spend is still unsent. The RPC response can
   arrive after inclusion. Distinguish unknown, rejected and mismatched
   responses from the three stages of execution observation. An unknown
   response remains unknown even when the transfer has a successor.
   Signing the next spend may fail partway through timestamping the final
   batch. Flag this height, count only recorded confirmations and leave
   the rest in `included_without_confirmation`. Reject a gap at any
   earlier height, two different nonzero timestamps at the same height
   or a timestamp on a later inclusion after an untimestamped one. Only
   the last recorded confirmation may lack a scheduled child spend.
   A partial batch must end at an operation that could prepare a child.
3. Report the first unsent index and its scheduled time. For a reused
   lane show the prior index, send delay and observed execution times
   relative to the scheduled reuse. The scheduler waits for the slot
   before checking its input or cancellation, so the elapsed duration
   must include that deadline. The driver can finish joining workers
   after it stops offering. Neither the reuse schedule nor the end of
   receipt collection establishes the exact instant of failure.
4. Find the earliest minimum over all complete half-open rolling minutes
   inside the lesser of the elapsed and scheduled durations. Use integer
   microseconds, group coincident observations and exclude missing
   confirmation times. Test fractional last seconds and windows spanning
   two fixed minutes. Return null before one complete minute.
5. Keep local observations separate from signed evidence. The external pin
   identifies the manifest only. This command does not verify blocks,
   transaction bodies, timing authenticity, balances or restart recovery.
   A missing inclusion or successor says only what the driver observed
   before it stopped. Do not infer loss, a root cause or successful
   finality from this report. Preserve the partial archive for separate
   verification.

## Local interruption

In a fresh four-validator Docker run, the driver recorded 962.916679
seconds before exiting. The same observer and four validators ran on one
host. The command reproduced the following results from the saved receipts.

| Observation | Transfers |
| --- | ---: |
| Scheduled | 198,000 |
| Unsent | 92,084 |
| Sent | 105,916 |
| Sent without an observed inclusion | 894 |
| Included without a recorded confirmation | 128 |
| Confirmed in the receipts | 104,894 |

The last three rows partition the sent transfers. Of those sent, 105,884
returned an admission and 32 had an unknown RPC outcome. All 32 had
recorded confirmations. A separate signed replay matched each of the
105,022 observed inclusions exactly once and found those 32 in block
1,730. The saved blocks authenticated execution through height 1,731.
Height 1,732 had no saved successor.

The first unsent slot was index 105,916 in lane 444. Its parent, index
104,892, was sent 3.540947 seconds late, leaving 5.768144 seconds until
scheduled reuse. It appeared at height 1,732. The slowest complete
minute was [902.463721, 962.463721) seconds with 5,772 confirmations,
228 below the required count. The last fixed minute, [900, 960), had
5,842 confirmations. The run failed. Neither the recorded gap nor the
size of the database identifies the cause.

## Independent repeat

A fresh genesis used the same Linux arm64 node and driver binaries,
four equal validators, one archival observer, FIFO, 1,024 lanes, 32
workers and 110 scheduled transfers per second. The guest retained four
virtual CPUs and 8 GiB of memory. Its sparse disk returned from 36 to
48 GiB, as in the [earlier run](qnr2-sustained.md#thirty-minute-results-at-250-ms).
The repeat avoided concurrent host builds and archive replays during
the offer period. A separate process sampled guest pressure once per
second. These changes prevent a controlled attribution of the interruption.

| Measurement | Repeat |
| --- | ---: |
| Offered, admitted and confirmed once | 198,000 |
| Confirmed during the offer period | 197,718 |
| Confirmed in the 1.647528-second drain | 282 |
| Confirmed TPS including drain | 109.899 |
| Slowest fixed minute | 6,489 |
| Slowest rolling minute | 6,288 |
| Confirmation p50 / p95 / p99 in seconds | 1.154 / 2.204 / 2.722 |

The slowest rolling minute was [1253.213976, 1313.213976) seconds.
The lowest rolling 30-second count was 3,011. Seven aligned seconds
had no confirmations. The rolling minute result does not imply
100 confirmations in each second.

Between the first and last five minutes the p95 time from send to
observed inclusion rose from 0.775 to 2.430 seconds. The p95 time from
observed inclusion to successor fell from 0.520 to 0.433 seconds.
Guest-wide full I/O stall time rose from 8.33% to 43.35% of the sampled
interval, using the change in the Linux I/O pressure full counter.
These measurements include the observer and local replay. They cannot
isolate a particular database, establish causation or measure physical
host flash wear.

Independent Linux and macOS signed replays reproduced the report at
height 3,451. Fees totaled 3,696,000 atoms. Validator credits of 1,789,384
and burns of 1,906,616 accounted for all fees. Live outputs totaled
99.999999999996304 QBTC. The interrupted attempt contributes no transfers
or time to the repeat.

All five nodes reached height 3,458 before the cold restart. They
advanced to 3,463 together in 250.703 seconds, excluding the offline
audits. Concurrent host snapshot and wallet checks overlapped the
restart. This measurement includes host contention. The five reopened
ledgers matched the same height 3,451 AppHash both before and after
restart. Data directories grew by 13.03 GiB during the load and
validator WAL usage decreased by 3.89 GiB across recovery. All gates
passed for this run without changing the interrupted result.

An offline recovery exercise used the repeat's authenticated history.
It exported [application state](qnr2-snapshot.md) at height 3,387,
restored a separate database, then applied the last 64 blocks containing
6,133 transfers. The full and restored applications agreed on both
execution hashes at every height. The restored database reopened at
heights 3,419 and 3,451. Both applications exported the same 7,224,962
bytes at height 3,451.

The [wallet index](qnr2-wallet.md#discover-outputs) returned 67 pages
across four owners and an empty address at each checkpoint and again
after reopening at the later height. All 1,024 earlier outputs had been
spent and replaced. Cross-height cursors and a rollback to the earlier
snapshot were rejected. The final pages were identical after reopening.
These operations ran separately from the measured offer window.
