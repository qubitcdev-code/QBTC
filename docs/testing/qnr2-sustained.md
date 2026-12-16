# Sustained QNR2 confirmation test

[Issue 203](https://github.com/qubitcdev-code/QBTC/issues/203) extends the
[concurrent workload](qnr2-concurrent.md). Use only new, isolated local
networks with four equal validators and one non-signing observer. Keep FIFO
ordering, the 128-input limit, transaction encoding, signed execution,
issuance, fee splitting and all other validity rules unchanged.

## Profile

The earlier 100 TPS offer filled consecutive blocks. With 128 inputs,
100 confirmed one-input transfers per second require an average interval
of at most 1.28 seconds even for completely full blocks. The local
`start --throughput` switch uses a 250 ms CometBFT commit timeout on all
five nodes. The ordinary timeout remains one second. The five-second
`--soak` setting and `--throughput` are mutually exclusive. Actual block
intervals include consensus and application work.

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

## Docker reproduction

Build static node and load executables for the Linux guest architecture as
in the [concurrent Docker setup](qnr2-concurrent-docker.md). In the guest,
keep qnr2_concurrent.py, qnr2_live.py, check_qnr2_live.py,
check_qnr2_concurrent.py and check_qnr2_sustained.py together. Reserve
172.29.198.0/24 exclusively for the private bridge. Use a fresh disk-backed
evidence directory and separate scratch space per container. Keep node
homes and signing keys out of the evidence directory.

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

Allow 12 GiB free on both the Docker and working filesystems for the full
run or 4 GiB for smoke. Keep a 3 GiB reserve throughout execution and
replay. The harness records the minimum observed free space in
resources.json. Preserve summary.json, resources.json and the public
evidence. Any failed gate fails the run.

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
Also copy `qnr2_retention.py` to the guest. Apply the storage profile only
at initialization. Preserve the workload, fees, verification rules and
time thresholds. Require the [same history checks](qnr2-retention.md)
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

## Optional cold restart after audit

For the compact run, add `--cold-restart` to both Python commands. This
adds a separate recovery check after the timed workload and the original
offline checks. Stop all nodes together, record every validator's sealed
segment sizes and SHA-256 digests, then restart the same five containers
with the same private homes. Require all five to catch up and advance at
least three heights beyond the highest stopped tip. Use a ten-minute
recovery limit and retain the three GiB free-space reserve. Stop cleanly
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

## Final 250 ms rehearsal with a cold restart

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

This result applies to this workload and host. Longer runs, diverse
signers and independent hosts still need separate measurements.
