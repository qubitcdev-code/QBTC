# Measuring QNR2 signed confirmation

[Issue 272](https://github.com/qubitcdev-code/QBTC/issues/272) tracks slow
synchronous admissions under load. A faster reply can coincide with a
slower confirmation. Measure both on the same payments.

## Hold the client fixed

In the candidate checkout, run this additional local restart test.
It starts the original homes with each packed journal layout, kills
and restarts a validator, then restores an observer snapshot into a
separate portable database. It checks that the restored validator
can rejoin after another forced stop. The Docker runs below exercise
payments under load.

```sh
go test -tags devnet_integration -count=1 -timeout=10m \
  -run '^TestThroughputQNR2Restart$' ./cmd/qnr2-node
```

Use the [200 TPS Docker workload](qnr2-200.md#reproduction). Build the
Linux driver once from the comparison base. A source match for
`cmd/qnr2-load` alone is insufficient because the driver also links the
ledger. Use the same executable and Python controllers for both runs.
For an ordinary comparison, run these commands from a clean base checkout
on the Linux guest. Set `candidate` to the absolute path to a separate,
clean checkout of the candidate.

```sh
work=$(mktemp -d /var/tmp/qnr2-compare.XXXXXXXX)
export CGO_ENABLED=0 GOWORK=off
go build -trimpath -buildvcs=false -o "$work/load" ./cmd/qnr2-load
go build -trimpath -buildvcs=false -o "$work/control" ./cmd/qnr2-node
(cd "$candidate" && go build -trimpath -buildvcs=false -o "$work/change" ./cmd/qnr2-node)
(cd "$work" && sha256sum load control change > inputs.sha256)
```

Before each run, verify `(cd "$work" && sha256sum -c inputs.sha256)`.
Pass `--load "$work/load"` to every run and vary only `--node` within a
pair. Check the two binary digests in the controller's `ready` event
against the expected files. Preserve the separate genesis pin for each
fresh network. Use the same driver for offline verification. Repeat in
reverse order. Compare flat and per-height journals separately.

Use `--resident-index --packed-journal --trim-observer-wal` in both
Python commands. For [per-height journals](qnr2-packed-journal.md#per-height-storage),
also pass `--height-journal` in both commands. Keep `verify-sustain`
on the fixed load binary and
use the original arguments for either layout. With `before` and `after`
pointing to separate evidence directories and `pin_a` and `pin_b` saved
independently at launch, the two replays are

```sh
"$work/load" verify-sustain "$before" 1800 200 "$pin_a"
"$work/load" verify-sustain "$after" 1800 200 "$pin_b"
```

After both signed replays and sustained checks pass, compare the
digests from the two ready events. Run this from `scripts/testnet-docker`
using absolute paths.

```sh
(cd "$work" && sha256sum -c inputs.sha256) &&
python3 -B - "$work" "$before" "$after" "$pin_a" "$pin_b" <<'PY'
import sys
from pathlib import Path
from check_qnr2_sustained import bounded_rows, require

work, left, right = map(Path, sys.argv[1:4])
pin_a, pin_b = sys.argv[4:]
require(pin_a != pin_b, "expected two fresh networks")
digests = {name: value for value, name in
           (line.split() for line in (work / "inputs.sha256").read_text().splitlines())}
require(digests["control"] != digests["change"], "expected different node builds")
expected = dict(duration=1800, rate=220, target_tps=200, lanes=2048, policy="fifo",
                compact_validators=True, cold_restart=True, resident_index=True,
                packed_journal=True, trim_observer_wal=True)
profiles = []
for directory, pin, node in ((left, pin_a, "control"), (right, pin_b, "change")):
    row = next(bounded_rows(directory / "events.jsonl"))
    require(row["kind"] == "ready" and row["manifest_sha256"] == pin, "wrong network")
    require(row["load_sha256"] == digests["load"], "driver changed")
    require(row["node_sha256"] == digests[node], "unexpected node build")
    require(all(type(row[k]) is type(v) and row[k] == v for k, v in expected.items()),
            "unexpected workload")
    profiles.append(row.get("height_journal", False))
require(all(type(p) is bool for p in profiles) and profiles[0] == profiles[1],
        "mixed or invalid journal layouts")
print("Matched driver", digests["load"])
PY
```

Keep four compact validators, one searchable observer, 220 offers per
second, at most 32 synchronous broadcasts in flight, 2,048 lanes,
128 inputs per block and a 250 ms commit timeout. Keep FIFO, signatures,
full rechecks, durable writes, polling and all deadlines.
Use independent 1,800-second runs
with the original rolling-minute, drain, search, replay, accounting and
restart checks. Report failures and resource costs alongside latency.

The clean build reproduces the workload. It cannot reproduce a trace
or the hash of a driver built with additional timing hooks. Record the
driver revision, toolchain, target, hook configuration and executable
digest with the results. The stock controller hashes the staging files
for the ready event. An additional diagnostic can verify the contents
of the image before key generation. After the build and before network
creation, create a stopped container with `--network=none`, copy out
`/load` and `/node`, compare both digests, then remove that container.
Use the same controller on both sides.

## Payment clock

For a payment included at height H, compute `ConfirmedUS - SentUS`.
The send timestamp follows lane and concurrency-slot acquisition.
Report scheduling slip separately. Admission takes `AckUS - SentUS`
and overlaps confirmation. `IncludedUS` follows local replay of H. The driver
checks the signed H+1 decision against the application and result
hashes of H before sampling one confirmation time for all payments
at H. A late reply does not move that sample.

## Diagnostic boundaries

Keep separate diagnostic runs with the same driver and passive timing
enabled on both sides. Use a common monotonic clock in one Linux guest.
Verify the boot and per-process time namespace offsets. Bound the mapping
to the original integer microsecond clock with paired reads. Join each
height and round to the signed block hash and part-set header. Count
distinct validator indices for the matching nonempty block. Report
reproposals, incomplete traces and catch-up separately.

| Interval | Boundaries |
| --- | --- |
| Waiting for a proposal | From send to the start of the proposal that includes the payment. A prior proposal starting after send does not prove the proposer already had the payment. |
| Proposal construction | From the proposer's decision to build through part creation, WAL flush and signing. If a send occurs during construction, charge only the remainder. |
| Distribution and votes at H | From the signed proposal to the next proposer's local commit time for H. Track third reassembly, third signed prevote, third signed precommit and local receipt of a quorum separately. |
| Next height | From that commit time to the start of the H+1 proposal. Application work and the commit timer overlap. |
| Successor proposal and delivery | Time construction again at H+1. Measure from signing to the observer's first decoded matching message, then to the first decoded copy of every required part. |
| Observer | Measure acceptance, reconstruction, outstanding votes and block-store publication. Bound visibility by the store unlock and a successful height lookup. |
| Client | From publication to the checked successor. Split out any driver backlog, residual retry sleep, RPCs and verification. |

With four equal validators, the third matching signature is the
earliest possible quorum. A node must still
receive and accept enough votes. Delivery includes scheduling, buffering
and decoding. Slow connections can overlap and peers can relay parts.
A matching copy can arrive before the observer is ready to accept it.
The block-store RPC can serve a signed decision before the observer
finishes applying that block.

Use the midpoint between the start of the block-store unlock and the
earlier of its completion and the first successful height resolution.
Report this visibility bracket separately from clock alignment error.
Count only the portion of each retry sleep after publication. A request
can already be in progress at publication. Check the full call spans
separately. Measure local replay, signing of dependent payments and
archival work at their actual heights. The terminal successor is checked
without applying or archiving it.

Reconcile the ordered intervals to each original receipt. Report
height-weighted distributions separately from payment-weighted ones.
Use the nearest rank for p99, rank 392,040 in a run of 396,000.
For a tail breakdown, in each run separately, order by
duration then ascending original index and select ranks 392,041 through
396,000. Use the same 3,960 payments for every interval within that run.
Their mean interval durations sum to the tail mean. Individual p99
values do not add. The two runs can have different payments in their
tails.
