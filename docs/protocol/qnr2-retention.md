# QNR2 local validator retention

[Issue 202](https://github.com/qubitcdev-code/QBTC/issues/202) compares
four compact validators against one archival observer on a new disposable
network. It preserves [execution](qnr2-execution.md), [recovery](qnr2-comet.md),
[finality](qnr2-finality.md), genesis, block limits and consensus parameters.

## Provisioning

Use `qnr2-node init --experimental --compact-validators --root NEWDIR`
to provision the five homes. Start them normally. Each validator's private
identity names the local `compact-v1` profile. A matching data-directory
marker binds it to that chain and peer. Reject unknown or inconsistent
profiles, an observer marked compact or a compact validator with an
existing transaction index. The marker detects accidental substitutions
within trusted local storage. It does not protect against a malicious
operator. No start flag or migration switches an existing home to pruning.
Without the init flag every home retains the original archive behavior.

## History

Disable the CometBFT transaction and event indexes on compact validators.
Use the observer for transaction search, old blocks and replay from genesis.
Keep this observer online, backed up and reachable inside the lab. An
outage longer than the validators' full-block window may require the
archive for catch-up. A single archive is a single point of failure for
historical reads. Do not restore old signing state.

Only after a new durable application commit at H = 80, 96, 112, ...,
request CometBFT retention from H - 63 inclusive. This gives a target of
64 to 79 recent full blocks after warm-up. Retries and failed writes never
advance the target. CometBFT handles pruning after saving engine state.
Requests can be missed on a crash or fail inside the engine. Check the
actual block base and archive availability separately. A later boundary
repeats the request at the new target. Older full-block RPC reads can
fail on validators even if the corresponding header is retained.

The engine protects evidence information. In v0.40.1 old metadata and
commits kept for that reason can remain below the new base indefinitely.
LevelDB compaction can delay physical reclamation. The complete local
QNR2 execution journal and decision index, live tree, permanent IDs and
signing state remain intact. Startup still checks the reconstructed
ledger, engine decision, indexed and latest application responses and
validator position before consensus. History retention reduces duplicate
storage. It does not bound total disk usage or journal replay time.

## Consensus write-ahead log

Keep CometBFT's regular consensus WAL writes, syncs and rotation. The
pinned version uses a 10 MiB rotation threshold and a 1 GiB soft group
limit checked periodically. It does not expose smaller limits through the
node configuration. Only the compact validator performs extra startup
maintenance, after startup and signer checks, while holding the application
database lock and before opening the engine. Never edit a running WAL.

Require a private directory, canonical contiguous numbered segments,
an active head, decodable records and an unambiguous end marker for
the durable application tip. Skip reclamation on uncertain history,
including malformed or incomplete records. Preserve the head, at least
the newest sealed segment, the segment containing the marker and every
later record. Remove only the older sealed prefix in ascending order.
A partial cleanup must leave that same recovery suffix intact. The
active engine remains responsible for its normal WAL recovery.

## Acceptance

- Exercise fresh opt-in, legacy identities, observer isolation and
  mismatched policy records. Verify boundary heights and exact replay.
- Preserve recovery records across valid, interrupted and repeated
  cleanup. Reject deletion on ambiguous, incomplete or damaged WAL input.
- On a fresh four-validator Docker network require the archive to serve
  from height one, observe advancing validator bases and unavailable
  pruned blocks, compare index, WAL and database bytes, and restart a
  validator after several rotations. Require continued transfers,
  returned votes, identical signed successors, independent accounting
  and matching reopened historical roots. Keep all keys outside evidence.

Run `go test ./cmd/qnr2-node ./internal/qledger` and
`go test -tags devnet_integration ./cmd/qnr2-node` on a host supporting
private loopback listeners.
