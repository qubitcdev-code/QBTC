# QNR2 local history and log rehearsal

[Issue 202](https://github.com/qubitcdev-code/QBTC/issues/202) tests an
opt-in storage profile on a new, disposable network. The signed archive
and all protocol rules are independent of the storage setting. See the
[retention rules](../protocol/qnr2-retention.md).

## Acceptance

Run the [live workload](qnr2-live.md) for 900 seconds, with a single
100 QBTC grant, four compact validators and an archival observer.
Stop the validators one at a time after 400, 465, 530 and 595 seconds.
Keep each offline for at least 20 seconds and the last for at least
240 seconds. Require a gap beyond the validators' complete block window
for the last interruption. Keep the observer online throughout. Require
continued execution, subsequent voting and transfers after recovery.
Use monotonic nanoseconds since the start of the driver's offer period for
each send and authenticated confirmation. Require nonoverlapping transfers,
exact agreement with the reported millisecond confirmations after truncation,
and a final confirmation at or beyond 900 seconds. The independent harness
must also observe at least 900 seconds. Compare wall timestamps separately
with the live workload's clock drift limit. Never subtract drift from the
required monotonic duration.
Record sealed WAL sizes and SHA-256 digests while stopped and after recovery. Require removal
of an old prefix and preservation of the latest sealed file on each restart.

After shutdown check the five historical roots at the same signed execution
height H, each surviving full block against the signed history through
H+1 and the absence of pruned block bodies. Compare all overlapping hashes
from the later local tails as a consistency check. This comparison alone
does not establish finality. Open the block stores read-only. Require 64 to 79 recent full blocks per validator and all
blocks on the observer, with the transaction index only on the observer.
Record the initial allocation and sample the five stores along with resource
measurements during the run. Report the growth in allocated bytes from the
first sample to clean shutdown. Live samples are approximate while LevelDB
rotates files. File allocation can lag logical
deletion because of LevelDB compaction. Neither total disk use nor recovery
time is constant. The offline WAL and file measurements are local evidence.

## Reproduction

Build the Linux binaries and prepare the local guest as in the live workload.
Copy qnr2_live.py, check_qnr2_live.py and qnr2_retention.py together. Allow
at least 4 GiB of free space. Reserve 172.29.202.0/24. Keep the manifest digest independently.

```sh
python3 -B qnr2_retention.py --node ./node --load ./load --evidence ./retention
./load verify ./retention
python3 -B qnr2_retention.py --verify ./retention
```

Only the Go verifier authenticates signatures. The Python check independently
replays monetary changes and checks the retention and recovery evidence.
Do not pass existing node directories to the harness.

For this long outage, the scheduled claimant can have no new earnings.
Starting at the usual rotating slot, take the first slot in cyclic order
whose unclaimed entitlement exceeds the one-atom charge. Determine it at
the same signing checkpoint as the live workload. Do not change the claim
rules. The serial driver waits until the observer's ABCI height has caught
up to the signing checkpoint before broadcast. A signed decision can be
visible before the observer has published its application state. This
synchronization is only for scheduling. Signed successors still determine
acceptance.
