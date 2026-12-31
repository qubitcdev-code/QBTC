# Sustained QNR2 confirmation test

[Issue 203](https://github.com/qubitcdev-code/QBTC/issues/203) extends the
[concurrent workload](qnr2-concurrent.md). Use only new, isolated local
networks with four equal validators and one non-signing observer. Keep FIFO
ordering, the 128-input limit, transaction encoding, signed execution,
issuance, fee splitting and all other validity rules unchanged.

The [two-hour profile](qnr2-two-hour.md) uses the same workload with
its own duration, resource budgets and independent manifest pin.
The separate [200 TPS experiment](qnr2-200.md) requires an explicit
target at generation and replay, a new manifest and its own thresholds.
Without the selector the controller still schedules 110 transfers per
second and checks the original 100 TPS target.
For [packed node journals](qnr2-packed-journal.md), pass `--packed-journal`
to both Python commands. The signed replay command stays the same.

## Profile

The earlier 100 TPS offer filled consecutive blocks. With 128 inputs,
100 confirmed one-input transfers per second require an average interval
of at most 1.28 seconds even for completely full blocks. The local
`start --throughput` switch uses a 250 ms CometBFT commit timeout on all
five nodes. The ordinary timeout remains one second. The five-second
`--soak` setting and `--throughput` are mutually exclusive. Actual block
intervals include consensus and application work. The throughput profile
also uses [larger block and index write buffers](qnr2-write-pressure.md)
to reduce repeated compaction at the cost of additional memory and
[a 5 ms idle gossip interval](qnr2-admission.md#backlog-and-idle-gossip)
to check for pending proposals and votes more often. The peer flush
timer stays at the 10 ms engine default.

Initialize with `--bench-grants 1024`. The 100 QBTC mining allocation
splits exactly into 1,024 equal grants. They serve as independent transfer
chains, called lanes below. The workload uses the existing four local
payout wallets. Indices and slots are zero-based.

* Schedule transfer i at offset i/110 seconds. Use lane i modulo 1,024.
  The first spend of each lane uses its corresponding genesis grant.
  Later spends consume output zero of transfer i - 1,024.
* Pay 8, 16 or 32 atoms by i modulo three. Send the remainder to slot
  (1 + lane modulo 3 + floor(i/1,024)) modulo four.
* Presign only the initial grants before starting the clock. Sign each
  follow-up using the prior output at its actual inclusion height once
  the observer's signed successor authenticates the prior execution.
  Abort if a lane is unavailable when needed. Never submit a replacement.
* Schedule continuously for 300 seconds at 110 offers per second, with
  at most 32 concurrent RPC calls. Keep replay, fee accounting, signing
  of additional spends and successor verification active throughout.
  Maintain a signed archive and admission, inclusion and confirmation
  receipts. Stop after all transfers have verified successors or fail
  after the bounded drain. A 30-second smoke profile exercises reuse
  and reconciliation but cannot establish sustained throughput.

## Acceptance

1. Count observations on the driver's monotonic clock. The live replay
   must verify each signed block, apply every transfer and confirm the
   resulting AppHash and LastResultsHash in the next signed block.
   Across each of five fixed, consecutive, half-open 60-second windows
   starting at the first scheduled offer, require at least 6,000 actual
   confirmations. Never move the start, skip warm-up or count an RPC
   acknowledgement as finality. Also report the minimum over every rolling
   60-second interval contained in the offer period, to detect dips across
   minute boundaries. On the integer microsecond clock a minimum occurs at
   zero or just after a confirmation leaves the left edge. Group identical
   timestamps. This additional diagnostic leaves the five original fixed
   acceptance windows unchanged.
2. Require at least 100 confirmed TPS across the entire run including
   drain and the final RPC worker join. Test thresholds using integer
   counts and microseconds before rounding. Report submitted, included,
   confirmed, still outstanding, per-fee latencies and aggregate rates.
   A late acknowledgement can extend drain time. Require all transfers
   to be sent within the offer window and acknowledged as admitted. Reject
   unknown or mismatched responses and any missed transfer.
3. Check the externally pinned genesis manifest and replay the complete
   signed archive offline. Check all five successors and reopened database
   roots at one execution height. Independently match every transfer body
   and fee to its expected lane and predecessor, reconcile every slot's
   balances, fees and rewards, and verify supply conservation. Require
   zero claims. Record resource usage and enforce disk safeguards.
4. Treat receipts and timing as local observations. Validator signatures
   bind decisions and execution commitments. They do not establish host
   timestamps, independent operation or public-network performance.

## Thirty-minute acceptance profile

[Issue 211](https://github.com/qubitcdev-code/QBTC/issues/211) adds a
separate 1,800-second run. Keep the original 30-second smoke and
300-second acceptance criteria. The thirty-minute profile requires all of
the following conditions.

* Use FIFO on a new internal Docker bridge with four equal compact
  validators and one archival observer. Specify both storage and cold
  restart flags. Keep the same 250 ms commit timeout, 1,024 independent
  grants, 32 RPC workers and authenticated dependency rules. A lane has
  about 9.31 seconds before reuse. An unavailable input fails the run.
* Schedule 198,000 signed transfers at 110 per second on one uninterrupted
  monotonic timeline. Admit and include each exactly once, with no late
  offers, unknowns, retries or lost payments. Count confirmations only
  after authenticating the signed successor. Combining shorter runs,
  resetting the clock or deferring offers to wait for funds is invalid.
* Require at least 6,000 confirmations in **every** half-open rolling
  60-second interval wholly inside the offer period. Check the exact
  microsecond minimum before rounding, including intervals that cross
  fixed minute boundaries. Report all 30 fixed minutes and the slowest
  rolling minute. Include drain and RPC completion in the overall
  threshold of at least 100 confirmed transfers per second.
* Report inclusion and confirmation latency overall and per fee class,
  fixed-minute backlog, peak unconfirmed count and outstanding transfers
  at the offer deadline. Stream signed blocks one at a time. Keep only
  the bounded receipts, per-lane state and compact block identifiers
  needed for independent replay. Verify all spends, owner balances,
  rewards and supply. The repeated 8, 16 and 32 atom fees sum to
  3,696,000 atoms. Reconcile the credited and burned amounts against
  actual participation. No claims occur in this workload.
* Use separate private disk-backed scratch directories and check for
  24 GiB free on the work and Docker filesystems plus 2 GiB of available
  guest memory before launch. Abort below 3 GiB of disk or 512 MiB of
  available memory. Use Linux MemAvailable so reclaimable cache does
  not count as an allocation failure. Sample the five nodes' CPU, memory,
  logs and storage about every three seconds, with at least 180 running
  samples and no gap exceeding 45 seconds in the offer window. Match the
  driver's UTC start marker to the guest's load event within five seconds.
  Count samples on the guest's monotonic clock from the marked start.
  Exclude samples during drain from the minimum count. Record the observed
  minima during the workload, replay and restart.
* Collect the five matching signed successors within 2,160 seconds of
  driver launch. Each node's observed height after collection must be
  at least H + 1 and no greater than its own tip on clean shutdown.
  Stop the nodes after collection and allow up to 900
  additional seconds for the driver audit. Preserve the measured
  interval. Independently verify the archive and reopen the five ledgers
  sequentially. Start the same five stopped containers together and
  require all to advance at least three blocks past the highest prior tip
  within 1,800 seconds. Stop them cleanly again. Check WAL recovery,
  block retention and all five durable roots at the original common
  execution height again. Allow at most 1,800 seconds per offline check.
  Run snapshot recovery and owner discovery outside the timed workload.
* Missing checks, incomplete data, resource exhaustion and failed
  shutdowns fail acceptance. Retain the available evidence and mark
  incomplete runs in `run-status.json`. The standalone checker requires
  a passing status written after cleanup. The performance measurement
  alone cannot certify recovery. This is local evidence for one host and
  four signing wallets. It makes no claim about public networks.

If the long driver saved partial receipts, keep the original failure and
use the [interruption report](qnr2-interruption.md) to investigate it.
Never append a second run or change the status to make a replay pass.

Use the same Linux guest setup and verifier files described below.
Reserve enough space for full journals, the archive and concurrent cold
startup. Keep the printed manifest pin separately and compare it on
every independent verification.

```sh
python3 -B qnr2_concurrent.py --node ./node --load ./load --sustain \
  --seconds 1800 --compact-validators --cold-restart --evidence ./sustained-1800
./load verify-sustain ./sustained-1800 1800
python3 -B check_qnr2_sustained.py --seconds 1800 --compact-validators \
  --cold-restart --diagnostics ./sustained-1800
```

The optional offline `--diagnostics` flag applies to both long profiles.
Run it on the same evidence after signature verification. It leaves the
evidence, the live measurement and all pass criteria unchanged. Compare
the result without its `diagnostics` field to the original `summary.json`.

* Report the exact slowest rolling interval and the number of aligned
  intervals below 100 TPS at widths of 1, 5, 10, 15, 30 and 60 seconds.
  Include empty intervals. Use half-open windows within the offer period.
  Never infer a per-second guarantee from a rolling minute.
* Group confirmations into six aligned five-minute periods. Use nearest
  ranks for the send-to-acknowledgement, send-to-observed-inclusion,
  observed-inclusion-to-successor and end-to-end latencies. Inclusion
  includes the local verifier's execution time. Count confirmations at or
  beyond the offer deadline separately. The full-run latency statistics
  still include these transactions.

## Docker reproduction

Build static node and load executables for the Linux guest architecture as
in the [concurrent Docker setup](qnr2-concurrent-docker.md). In the guest,
keep qnr2_concurrent.py, qnr2_live.py, check_qnr2_live.py,
check_qnr2_concurrent.py, check_qnr2_sustained.py and qnr2_retention.py
together. Reserve 172.29.198.0/24 exclusively for the private bridge.
Use a fresh disk-backed evidence directory and separate scratch space
per container. Keep node homes and signing keys out of the evidence
directory.

```sh
python3 -B qnr2_concurrent.py --node ./node --load ./load \
    --sustain --seconds 300 --evidence ./sustained-300
./load verify-sustain ./sustained-300 300
python3 -B check_qnr2_sustained.py --seconds 300 ./sustained-300
```

After collecting all five signed successors the driver writes a local
`collected` signal. Stop the five nodes at that point, while the driver
audits its own ledger. This keeps a slow local audit from advancing the
retained block window beyond the transfer checkpoint. The signal is only
for shutdown coordination. A successful exit, pinned replay and checks
on the actual saved decisions and reopened stores remain mandatory.

The first command pins the coordinator manifest before starting the load.
Record the printed SHA-256 outside the evidence directory. The harness
requires a clean exit from all five nodes, compares the evidence manifest
and the Go replay digest to the original pin, checks all five durable
roots and runs the independent checker before cleanup. The next two
commands repeat the archive checks without node homes. Compare the
printed verifier digest with the separately saved pin on every replay.

Allow 12 GiB free on both the Docker and working filesystems for the
300-second run, 24 GiB for 1,800 seconds or 4 GiB for smoke.
Keep a 3 GiB reserve throughout execution and replay.
The harness records the minimum observed free space in
resources.json. Preserve summary.json, resources.json and the public
evidence. Any failed gate fails the run.

### Checking historical reports

The [standard publication check](https://github.com/qubitcdev-code/QBTC/issues/247)
keeps older partial reports readable. Where present, the summary uses
integer `offered_tps` of 110 and `lanes` of 1024. Its `profile` and
`sustained_100_tps` must agree with the recomputed result. The resource
report uses integer `rate` of 110. Keep these fields in their original
files. Neither standard file carries `target_tps` or `sustained_200_tps`,
even with a null or false value.
To reproduce historical output bytes, the standard checker emits
`sustained_100_tps` immediately before `lanes`. Readers accept either
key order.

Keep both success flags out of workload metadata. Only the computed
summary may report a throughput result. This applies to the benchmark
record and the ready, load and replica observations for either target.

These checks leave the existing requirements for missing files unchanged.
Always use the result recomputed from receipts after signed replay. Only
the pinned and observer maintenance profiles reproduce both publications
in full.

## Driver interface

For manual operation, use private disk-backed temporary directories.
Keep the public manifest in the evidence directory. Only the live driver
mounts the payout keys, on a separate read-only volume.

```sh
/load sustain /out /keys "$subnet" 300
/load verify-sustain /out 300
python3 -B check_qnr2_sustained.py --seconds 300 /out
```

After stopping all nodes cleanly, run `/load replica /out /data/qnr2.db`
for each database separately. For smoke replace 300 with 30 in all three
commands. The ordinary `bench` and `verify` commands retain their previous
single-use grant checks. The Python checker always requires a separate
successful Go signature and execution verification.

## Combined retention run

To test the same five fixed windows while pruning, repeat the full run on
a separate new network with `--sustain --seconds 300 --compact-validators`.
Apply the storage profile only at initialization. Preserve the workload,
fees, verification rules and time thresholds. Require the
[same history checks](qnr2-retention.md)
against the signed archive at shutdown. Compare the common retained
suffix, block parts, transaction index and per-store allocations on the
four validators and the archive. Signatures authenticate history up to
the successor at H + 1. Compare later hashes at every overlapping height
as a local consistency check. Keep the inventory in `compact.json`.
Run the offline throughput checker with `--compact-validators` as well
to repeat these inventory checks.

This profile has no mid-run restart. It measures the on-disk effect of
full block pruning with active WALs. Use the separate restart rehearsal
to measure WAL reclamation. Node growth excludes the driver, public
evidence, offline verification scratch space and container logs.

## Cold restart after audit

For the 300-second compact run, add `--cold-restart` to both Python commands.
The 1,800-second profile always requires recovery. Run the separate
recovery check after the timed workload and the original
offline checks. Stop all nodes together, record every validator's sealed
segment sizes and SHA-256 digests, then restart the same five containers
with the same private homes. Require all five to catch up and advance at
least three heights beyond the highest stopped tip. Use a ten-minute
recovery limit for the 300-second test and thirty minutes for the
1,800-second test. Keep the 3 GiB free-space reserve. Stop cleanly
again. Verify that every validator removed a nonempty sealed prefix,
preserved the recovery suffix and reduced its allocated WAL bytes.
Distinguish removed file lengths from allocated WAL savings.

Repeat the read-only block inventory and reopen every ledger. Require
continued history across the restart on all five stores, agreement at
every overlapping height and the original execution root at the signed
transfer height. The observer must retain the entire chain. Record these
observations in `cold.json`. Stop times, WAL measurements and blocks
beyond the signed successor are local observations. They do not add
signed evidence for later heights. The restart interval and its storage
changes are excluded from the throughput and primary resource figures.
The minimum free space covers the entire experiment, including recovery.
The checker requires both flags for evidence marked as a cold run.
Do not use this operation for live maintenance on a shared network.

## Observer WAL rehearsal

[Issue 242](https://github.com/qubitcdev-code/QBTC/issues/242) adds
`--trim-observer-wal` to the compact cold run. Use the Linux binaries and
fresh private directory from the setup above. Keep the original manifest
digest separately when the controller prints it. This five-minute pilot
uses a new internal bridge. The checker requires at least 30 active
resource samples across the five-minute offer window, with at most 45
seconds between samples. It verifies their timing against the driver.

```sh
python3 -B qnr2_concurrent.py --node ./node --load ./load --sustain \
  --seconds 300 --compact-validators --cold-restart --resident-index \
  --packed-journal --trim-observer-wal --evidence ./archive-300
./load verify-sustain ./archive-300 300
python3 -B check_qnr2_sustained.py --seconds 300 --compact-validators \
  --cold-restart --resident-index --packed-journal --trim-observer-wal ./archive-300
```

For 30 minutes replace 300 with 1800 throughout. The [two-hour
profile](qnr2-two-hour.md) also requires its independent manifest pin.
The resident index and packed journal flags are optional. Repeat all
selected flags on the Python checker. On an interrupted long run pass
`--trim-observer-wal` to `inspect_qnr2_interruption.py` as well. That
diagnostic records the request only.

The controller passes the [startup flag](../protocol/qnr2-retention.md#optional-observer-maintenance)
only to the observer. It has no effect at genesis. At shutdown hash all
five sets of numbered segments. Require a natural rotation (at least
10 MiB per sealed file), a removed contiguous prefix, an unchanged
recovery suffix and a drop in allocated WAL bytes on each node. Match
the observer's startup receipt to its previous durable height and the
exact number of removed files. A size reduction from ordinary engine
rotation alone fails this check. Keep the first stopped and restarted
allocations separate from live peaks and from sealed file lengths.

Run `/load observer-history /data` against the stopped observer's
read-only data directory on each side of the restart. Check body parts,
their stored inclusion proofs, the absence of orphaned parts,
header metadata and hashes by height from block one. Check the block
hash index and query each height through CometBFT's transaction index.
Look up every transaction again by its hash. Both paths must return the
original bytes and position and an empty success result. In block order,
hash the concatenation of the eight-byte height, four-byte zero-based
position (both big-endian) and 32-byte SHA-256 of each transaction.
Empty blocks contribute no bytes. The Python checker recomputes this
digest from the signed history and requires the same total and digest
after recovery. It also reproduces the published storage and resource
reports. The local WAL receipts and index observations are not signed
consensus commitments. Archive growth and startup replay still require
disk and time budgets.

## Initial measurements at 500 ms

The initial profile was measured in two independent five-minute runs on a
single Linux arm64 Docker VM with four virtual CPUs and approximately 4 GiB of RAM. Each
started from a fresh manifest with four validators and one observer.
The first kept all blocks. The second used compact validators and the
same archive policy on the observer. Both used 500 ms before the ledger
optimizations and stopped nodes after the driver's local audit. Do not
infer a mainnet capacity or a causal speedup from these two runs.

| Measurement | All archives | Compact validators |
| --- | ---: | ---: |
| Sent, admitted, included and confirmed after drain | 33,000 each | 33,000 each |
| Rejected or unresolved | 0 | 0 |
| Confirmed in the offer period | 32,882 | 32,830 |
| Waiting for inclusion at 300 s | 118 | 91 |
| Waiting for a successor at 300 s | 0 | 79 |
| TPS during the offer period | 109.607 | 109.433 |
| TPS including drain | 109.501 | 109.479 |
| Lowest rolling 60 s TPS | 106.883 | 107.300 |
| Drain (s) | 1.365820 | 1.426948 |
| Confirmation p50 / p95 / p99 (ms) | 1499 / 1976 / 2353 | 1458 / 1850 / 2001 |
| Sum of mean node CPU (one core = 100%) | 106.59% | 114.95% |
| Highest sampled single-node RSS (MiB) | 242.58 | 228.39 |
| Total node data growth (GiB) | 4.614 | 3.376 |
| Execution height checked on five reopened ledgers | 403 | 414 |

Successive fixed-minute confirmation rates, measured from the first
scheduled offer, were 107.633, 109.933, 109.733, 109.083 and 111.650 TPS
with full history, and 107.300, 109.533, 110.150, 110.367 and 109.817 TPS
with compact validators. Each run spent 616,000 atoms on fees and left
99,999,999,999,999,384,000 atoms in live outputs. The burned and credited
amounts were 308,117 and 307,883 atoms in the first run and 308,000 and
308,000 atoms in the second. The split depends on actual block votes.
The two networks have different roots. Compare replicas within each run.

In the compact run all four validators kept full blocks 369 through 436
(68 blocks each) and the observer kept all 436. Each validator allocated
44.82 MiB for its block store and had no transaction index. The observer
allocated 175.66 MiB for blocks and 174.20 MiB for its transaction index.
The four validator WALs still occupied 1.46 GiB combined before restart.
The measured 26.8% reduction in total node data growth covers this sample,
including the final audit period. It is not a long-term storage bound.

## Timing experiment

Two further 500 ms runs stopped before the offered workload ended.
The driver refused to reuse an unconfirmed output at transfer 23,453
and 16,949 respectively (zero-based). The failures occurred after
213.28 and 155.27 seconds, before the cold restart phase. These
incomplete runs do not meet the target. A slower execution path can build
a backlog that consumes all 1,024 lanes.

Evaluate a 250 ms local commit timeout to give consensus and execution
more time within the 1.28 second block budget. Keep the offered rate,
lane count, signature and successor rules, fee checks, block limits
and acceptance thresholds unchanged. Compare the five fixed windows,
the rolling minimum and drain, and repeat the cold recovery check.

## Reducing per-transfer work

Keep a private copy of the exact most recent encoded journal row in
the in-memory checkpoint. Compare every byte with the last stored
entry when pinning the current state, including on admission and
recheck. Keep checking the height, tree root, chain digest on recovery
and request fingerprints. Never retain a bbolt slice after its read
transaction. The memory cost is at most one additional encoded block
per published checkpoint. Do not cache a validity decision, a signature
or an authorization result.

Predict the root in a read-only transaction from the sorted final
edit for each distinct key. The update walks and authenticates the
same paths as the durable write. Accumulate intermediate nodes in
memory only. Commit still rechecks the published state, applies the
edits to the real buckets, compares the predicted root and persists
the full journal and decision index with normal synchronization.

For acceptance compare predictions against applied and audited roots
for inserts, changes, removals, absent keys and empty values. Exercise
invalid keys, corrupt touched paths and failed commits. Check detection
of same-length journal edits after commit and after reopening, including
a changed last byte. Require unchanged vectors and crash recovery.
Run the microbenchmarks below separately from the Docker rehearsal.

## Repeated public keys

Measure the cost of expanding a packed ML-DSA-65 public key on every
input versus keeping a bounded set of decoded public keys. The four
test owners repeat frequently, so report the warm case separately
from an uncached signature verification. Results do not generalize
to unrelated first-time senders.

Accept a cached key only after checking the input owner and matching
all packed public key bytes. Verify every signature against the full
spend digest and context even on a hit. Populate a slot only after a
successful verification. Publish immutable entries in 32 fixed slots
per process. Concurrent replacements and collisions can only change
the amount of decoding work. Retain no private key, input reference,
message digest, signature or authorization result. No cached data is
persisted. Require tests for a changed signature, message and owner,
packed key mutation, slot collisions and concurrent use.

## Performance under load

At 250 ms the timing-only build still exhausted its confirmed inputs
at index 21,168 (195.88 seconds elapsed at exit). With read-only root
prediction and exact row pinning it reached index 30,702 (279.26
seconds at exit). Adding public key reuse and the early shutdown signal
still exhausted a lane at index 30,065 (273.75 seconds at exit). None of
these incomplete runs qualifies. These times
include detection and shutdown. Shared-host scheduling varied between
runs. The driver never increases the lane count or spends a pending
output to continue the measurement.

On Apple Silicon, three 500 ms microbenchmark runs per case with
GOMAXPROCS=3 measured the following medians. The row test compares
independent 690 KiB buffers. The tree test changes 384 records on
4,096 populated keys. The signature test uses one repeated public key
and verifies the signature each time.

| Operation | Previous path | Optimized path |
| --- | ---: | ---: |
| Predict tree root | 10.46 ms | 4.70 ms |
| Compare journal row | 470.28 us | 30.54 us |
| Verify repeated signer | 220.47 us | 86.97 us |
| Allocated bytes per repeated verification | 33,328 | 528 |

These results precede the final path staging change. The microbenchmarks
compare operations within one binary. They omit
consensus, gossip, unrelated senders and storage synchronization.

```sh
GOMAXPROCS=3 go test -run '^$' -bench 'Benchmark(Preview|Pin|SpendKeys)' \
  -benchtime=500ms -benchmem -count=3 ./internal/qtree ./internal/qledger
```

## Staging changed tree paths

Discard a newly built path as soon as another edit supersedes it in
the same block. Keep retired snapshot nodes distinct from unpublished
nodes. If a retired node is restored byte for byte, leave the original
stored node untouched. Publish the sorted net change only. Authenticate
every first read of a stored path. Read an unpublished node by value
from the private batch that computed its digest.

For an initially empty tree and N distinct inserts, stage exactly
2N - 1 live nodes and zero deletes. Cover the restoration of a retired
node, removal after restoration, repeated edits to shared paths, an
identical rewrite, and agreement with an independently rebuilt tree.
Recheck the full signed workload with the same confirmation criteria.

On the same 4,096-key benchmark, three runs after this change gave
medians of 4.74 ms for apply and rollback and 3.04 ms for read-only
prediction. Allocations per prediction fell from 9,904 to 5,058.
These timings are local diagnostics. Compare signed confirmations on
a fresh network to evaluate the complete application.

## Completed transfers with an incomplete cold audit

The first run after the staging change confirmed all 33,000 transfers.
The minimum fixed minute was 107.983 TPS, the slowest rolling minute
106.100 TPS and the average including drain 109.572 TPS. Replaying
the signed archive with the same driver against the parent ledger
and the optimized ledger produced byte-identical reports at height
589. All five reopened databases matched before cold restart. A
Docker log read timed out in the fourth post-restart audit after
three replicas had passed. This run failed the combined gate.

A single timeout while reading the output of an already successful
offline container may be retried once against the same container ID.
Discard partial output, recheck disk space and preserve the original
offline deadline. A second timeout or any other failure is terminal.
Never retry submissions, alter the timing window, reapply transactions
or accept a missing replica. Test the successful retry and failure
paths independently.

## Five-minute results at 250 ms with a cold restart

On a new compact network the driver verified signed successors for all
33,000 transfers without rejection or unknown admission.
The five fixed-minute rates were 107.967, 109.333, 110.2, 110.85, 109.383 TPS.
The lowest rolling minute was 106.633 TPS. During the offer period,
32,864 transfers reached a verified successor (109.547 TPS).
At 300 seconds, 97 remained outside a block and 39 awaited
a signed successor. With the 0.943711 s drain the overall rate was
109.655 TPS. Confirmation p50, p95 and p99 were 1239, 2047 and
2452 ms. The sum of mean node CPU percentages was
154.83% (one core = 100%). The highest sampled single-node RSS was
232.29 MiB. Node data grew by 3.387 GiB before recovery.

All five nodes stopped at height 569. They reached height 573 within
37.124 seconds of starting the cold recovery. The four validators
reclaimed a combined 1,533,049,219 bytes of sealed WAL segments and
kept 77 full blocks each. The archive kept all 573 blocks. Recovery
time includes local database checks and consensus startup. It
excludes the final offline audit.

The five ledgers agreed at execution height 560 before and after
restart. Offline replay on Linux and macOS matched the independent
balance and fee checks. The same verifier built against the parent
ledger (0500f7e) reproduced the full report byte for byte. The
remaining live outputs totaled 99,999,999,999,999,384,000 atoms. Of
616,000 fee atoms, 315,188 were burned and 300,812 credited.

| Commitment | Hex digest |
| --- | --- |
| Manifest SHA-256 | `9a14beead33cc5fea5ad808631a5b1782a65b89bfca60efe7479cd3ec193a7fc` |
| AppHash | `2978674a27f466c6da674802560f4da6fcd667683b18d4ee1426ae39866eff98` |
| LastResultsHash in the successor | `3863c97d9ed6345b5657cd9926712b803eb08711b6df33a4b5b59cd80afe773a` |

This result applies to the five-minute workload on one host.

## Thirty-minute results at 250 ms

A private Linux arm64 VM with four virtual CPUs and 8 GiB of
memory ran the FIFO profile on an internal Docker bridge. All 198,000
signed transfers were admitted, executed and confirmed once. No
acknowledgements were unknown and no transfers were rejected or lost.
During the 1,800-second offer period, 197,716 transfers reached
a verified successor (109.842 TPS). At the deadline 174 still awaited
inclusion and 110 awaited a successor. With a 1.744874 s drain the
overall rate was **109.893 confirmed TPS**. Peak backlog was 473.

All 30 aligned minutes passed (108.033 to 111.367 TPS). The slowest
rolling minute ran from 1699.777356 s to 1759.777356 s. It included
6,319 confirmations. Shorter intervals show batching. For example,
seven aligned one-second intervals had no confirmations.

| Seconds | Lowest rolling count | Lowest rolling TPS | Aligned intervals below 100 TPS |
| ---: | ---: | ---: | ---: |
| 1 | 0 | 0.000 | 737 of 1,800 |
| 5 | 287 | 57.400 | 28 of 360 |
| 10 | 832 | 83.200 | 4 of 180 |
| 15 | 1,419 | 94.600 | 0 of 120 |
| 30 | 3,021 | 100.700 | 0 of 60 |
| 60 | 6,319 | 105.317 | 0 of 30 |

### Latency over time

The full run including drain had confirmation p50, p95 and p99 of
1,224, 2,305 and 3,102 ms. Its maximum was 4,294 ms. The following
p95 values in milliseconds group by confirmation time and exclude
the 284 confirmations in the drain. Percentiles do not add.

| Minutes | Confirmed | RPC ack | Inclusion | Successor wait | Confirmation |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 0-5 | 32,888 | 29 | 782 | 428 | 1176 |
| 5-10 | 32,994 | 100 | 898 | 424 | 1238 |
| 10-15 | 32,989 | 152 | 1160 | 429 | 1456 |
| 15-20 | 32,938 | 263 | 1585 | 430 | 1906 |
| 20-25 | 32,980 | 321 | 1823 | 427 | 2129 |
| 25-30 | 32,927 | 455 | 2809 | 455 | 3188 |

The interval from sending a transfer to observing its inclusion grew
more than the wait for a verified successor. This includes the local
verifier's work. The measurement does not isolate the cause. Do not
extrapolate to longer runs, diverse workloads or independent hosts.

### Storage and recovery

The harness took 579 samples inside the offer window. Across all
582 samples including boundary observations, the five nodes' mean CPU
percentages summed to 96.34% (100% represents one core). The highest
sampled single-node RSS was 458.93 MiB. Node data allocation grew by
13.068 GiB and Docker log files grew by 1,031 bytes. Log file growth
excludes the separate consensus WAL. The guest retained at least
19.22 GiB of free disk and 5.93 GiB of available memory at the
recorded checks.

The five nodes reported height 3,348 after collection. They stopped at
3,351 or 3,352. On a simultaneous cold start all five reached 3,356 in
187.733 seconds. This time excludes offline audits. The validators
removed 4,199,518,437 bytes of sealed WAL and retained 76 full blocks
each. The observer retained all 3,356 blocks.

Each of the five reopened ledgers reproduced the signed root at height
3,346 both before and after restart. A Linux replay and a native macOS
replay matched the same full execution report byte for byte. The ledger
from `8659726` also reproduced it with only the 1,800-second duration
enabled in its load tool. The unspent outputs totaled 99,999,999,999,996,304,000
atoms. Of 3,696,000 fee atoms, 1,784,300 were credited and 1,911,700 burned.
No rewards were claimed.

| Commitment | Hex digest |
| --- | --- |
| Manifest SHA-256 | `987ea94d326d0a17efa29a581a003b3e6fddf63b41c5d8150c1ab9a3f0623db5` |
| AppHash | `ea249eab01fec6661219dd15df746e5f2fa3208e9ad3c54cc1fba368c9c09e1f` |
| LastResultsHash in the successor | `484e2b6b054003052993dd3f71807d32c169b89e759e21e0309c7115521efaeb` |

### Separate snapshot and wallet checks

The standard harness removes disposable homes. For this run, a local
wrapper retained one stopped application and its engine history without
signing keys after the audits. The following checks ran outside the timed
profile using [offline recovery](qnr2-snapshot.md) and the
[historical wallet index](../protocol/qnr2-owner-index.md).

The 7,325,357-byte snapshot at 3,346 replayed through 3,356. The original
database digest stayed unchanged. Exporting the same height from the
recovered application reproduced every byte of the snapshot. Its SHA-256
was `f00eb72d5bbded0d32448255549e2422cdd77c5071dca556459172f59583a8df`.
The logical application file size fell from 1,163.84 to 189.62 MiB.
An audited open took 79.96 s for the original and 6.04 s for the recovered
database. These observations include possible filesystem cache hits.
They exclude consensus storage and the retained source.

Independent reconstruction matched the header, all 199,024 permanent IDs
and 1,024 live outputs. Four owners held 122, 219, 341 and 342 outputs.
On Linux and macOS the wallet verified all 66 populated pages plus one
empty result on startup and reopen. The index describes height 3,346.

The version 1 snapshot used 200,049 of 262,144 allowed records. At one new ID per
transfer and constant live output count, 62,095 further transfers would
fill that version's record budget in about 9.4 minutes at 110 TPS.
The [version 2 extension](../protocol/qnr2-snapshot.md) supports larger
sets of permanent IDs within the same 32 MiB file limit. The extension
was tested separately. Neither limit affects block production.
