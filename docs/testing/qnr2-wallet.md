# QNR2 local light wallet

[Issue 204](https://github.com/qubitcdev-code/QBTC/issues/204) |
[Proof rules](../protocol/qnr2-wallet.md) |
[Historical owner index](../protocol/qnr2-owner-index.md) |
[Live owner index](../protocol/qnr2-follow.md)

## Trust and scope

Use one trusted workstation, a private state directory and a trusted
clock. Use an isolated QNR2 observer with its transaction index enabled.
Obtain the binary manifest and pin its SHA-256 separately at creation.
Do not learn the pin from the server. By default the client downloads
proofs and signed headers. Only live owner discovery downloads and
executes full blocks. The wallet never participates in consensus.
A quorum attests execution.
The original validator set must remain trustworthy and unchanged.

Supply an explicit numeric loopback or private IPv4 address and port.
Provide the SHA-256 in lowercase hex. A new client requires --init and a
nonexistent directory. Subsequent invocations reopen that directory
without --init. Protect the directory against replacement or rollback.
The client persists the last accepted signed checkpoint, including the
chain identity, across queries and restarts. Preserve this state across
upgrades. Loss of local state requires a new trusted starting point.
Each latest-state response requires a signed header no more than
60 seconds old or 5 seconds in the future. Refuse lower heights, a
different block at the same height, inconsistent adjacent links, time
regression or a caller's unmet minimum execution height. Do not wait
for the server to meet a minimum height. A peer may withhold information
or serve a recent but older state within these limits.

## Start

Build with Go 1.25 or later. Set RPC to the observer's address and
PIN to the trusted digest. Use --experimental for this disposable profile.

```sh
go build -o ./qnr2-wallet ./cmd/qnr2-wallet
./qnr2-wallet --experimental --rpc "$RPC" --manifest manifest.bin --pin "$PIN" \
    --state ./wallet-state --init <<'JSON'
{"method":"status"}
JSON
./qnr2-wallet --experimental --rpc "$RPC" --manifest manifest.bin --pin "$PIN" \
    --state ./wallet-state --listen 127.0.0.1:28700
```

Without --listen, one request is read from standard input. In server
mode use POST /qnr2/v1/wallet on the explicit IPv4 loopback address,
with the corresponding Host, application/json and no Origin. No public
listener, browser CORS access, TLS, multi-user authentication or custody
is provided. Only run where local processes are trusted. Never pass
private keys, recovery material or wallet files to the API.

## Version 1 requests

Use one JSON object per request, up to 256 KiB. Hashes are 64 lowercase
hex digits. Outpoints use a QNR2 transaction body ID, a colon and the
zero-based canonical decimal output index. Send atom amounts and
heights as decimal strings to preserve precision in JavaScript.

- `{"method":"status"}` verifies the latest available signed header.
  Its AppHash describes execution one height earlier.
- `{"method":"coins","points":["<body-id>:0"],"owner":"<owner-id>","min_height":"1"}`
  checks one to sixteen distinct outpoints at a common committed
  height. Each result includes presence and, if present, value in atoms
  and QBTC, owner and first spend height. With an optional owner filter
  the sums cover only matching requested outpoints. The response still
  includes every requested proof result. This is not address discovery.
- `{"method":"submit","signed_tx":"<base64>"}` accepts one previously
  signed ordinary QNR2 transfer. Check the network, every proven input,
  signature, output and fee locally before sending the exact bytes once.
  No server-side signing or claim submission. Admission is the RPC
  server's report only. A timeout or mismatched acknowledgement means
  unknown admission. Check the CometBFT transaction hash before any retry.
- `{"method":"receipt","hash":"<comet-hash>"}` checks transaction inclusion
  and successful execution through its signed successor. This explicitly
  historical operation can verify older decisions. It never advances or
  rewinds the current checkpoint. A missing proof, index or successor
  cannot establish either rejection or finality.

- `{"method":"discover","owner":"<owner-id>","min_height":"1"}` lists
  historical outputs from an explicitly configured local snapshot.
  See [Discover outputs](#discover-outputs) for the optional cursor.
- `{"method":"discover_live","owner":"<owner-id>","min_height":"1"}`
  follows a pinned snapshot to one fresh signed checkpoint.
  See [Follow a snapshot](#follow-a-snapshot) for the required flags,
  catch-up limit and pagination rules.

All methods except receipt accept optional min_height. Every success
includes the execution height
`height`, `chain`, `app_hash`, `results_hash`, the signed successor block
hash `successor` and its consensus timestamp `signed_at`. A submit response
describes the verified state used to preview the spend. Only a receipt
with `confirmed: true` identifies its authenticated execution height.
Concurrent calls to the gateway are serialized. Each query has a finite
timeout. Transport failures never trigger automatic transaction replacement.
The wallet rechecks freshness and the deadline after saving a checkpoint.
An expired query returns no balance. If the transfer preview expires before
the first send, the wallet does not broadcast. After a send, a missing
acknowledgement still means unknown admission.

## Acceptance

Exercise missing and spent coins, a 100 QBTC grant, signed spending with
an exact fee, recipient balance, a historical receipt, stale, malformed
and wrong-network responses and cursor recovery. Require a signed
successor before reporting finality. Compare validator and observer
checkpoints. Run the gateway on an isolated guest without host port
publishing, node homes or signing keys. Use a separate client for the
disposable test transfer. No production or Web deployment is implied.

## Integration notes

The service is a trusted local verifier. Keep the observer on the private
network. An explorer or distribution backend can call this service from
the same host and use the returned checkpoint to correlate reads.

```sh
curl --fail-with-body --max-time 25 \
  -H 'Content-Type: application/json' \
  --data '{"method":"status"}' \
  http://127.0.0.1:28700/qnr2/v1/wallet
```

| Method | Additional fields on success |
| --- | --- |
| status | No additional fields |
| coins | Ordered `coins` with `point` and `present`. A present coin includes `owner`, `atoms`, `qbtc` and `first_height`. An owner filter also returns `owner`, `known_atoms` and `known_qbtc` at the top level. |
| submit | `body_id`, `hash`, `fee_atoms`, `admission` (`admitted`, `rejected` or `unknown`) |
| receipt | `hash`, numeric zero-based `index` and `confirmed` set to true |
| discover | `historical`, `snapshot_sha256`, `owner`, `total_outputs`, `total_atoms`, `total_qbtc`, `offset`, `coins` and optional `next_cursor` |

A wallet should store each outpoint and its transaction hash separately.
Compute the CometBFT hash as SHA-256 of the original signed bytes before
calling submit. On an uncertain reply use this hash to check the receipt.
Do not infer that coins are spendable before their first eligible height.
Each batch has one checkpoint. Two calls at different heights cannot be
added together as a single snapshot. A proof of absence says nothing about
the identity of the spender.

An HTTP failure has an `error` string. Invalid JSON or unexpected fields
return 400, oversized input returns 413 and unsupported media returns 415.
A malformed request path, nonlocal request or wrong method is rejected.
Parameter, proof, freshness and unavailable-index errors return 422. An
expired request may return 504. Treat every failure as inconclusive about
the finality of a transfer. Do not parse human-readable errors as stable
machine codes.

### Follow one payment

Start with the locally signed transfer. Keep its expected chain ID,
CometBFT hash, QNR2 body ID, output index, owner and atom amount
together. Derive both identifiers from this same signed transfer.
Store its bytes locally before calling submit. Never
use the CometBFT hash as the body ID. For the rehearsal below, output
zero pays eight atoms and output one returns change.

The following read-only example uses curl and jq on the gateway host.
Set CHAIN, HASH, BODY_ID, OWNER and ATOMS from the intended payment
before running it. It verifies the receipt first and then checks whether
output zero is still unspent. Decimal amounts and heights remain strings.

```sh
set -eu
: "${CHAIN:?}" "${HASH:?}" "${BODY_ID:?}" "${OWNER:?}" "${ATOMS:?}"
wallet_rpc() {
  curl --noproxy '*' --fail-with-body --silent --show-error --max-time 25 \
    -H 'Content-Type: application/json' --data-binary "$1" \
    http://127.0.0.1:28700/qnr2/v1/wallet
}
receipt=$(wallet_rpc "$(jq -cn --arg h "$HASH" '{method:"receipt",hash:$h}')")
height=$(printf '%s' "$receipt" | jq -er --arg c "$CHAIN" --arg h "$HASH" '
  select(.chain == $c and .hash == $h and .confirmed == true) | .height')
point="$BODY_ID:0"
request=$(jq -cn --arg p "$point" --arg o "$OWNER" --arg h "$height" '
  {method:"coins",points:[$p],owner:$o,min_height:$h}')
state=$(wallet_rpc "$request")
printf '%s' "$state" | jq -e --arg c "$CHAIN" --arg p "$point" \
  --arg h "$height" --arg o "$OWNER" --arg v "$ATOMS" '
  select(.chain == $c and (.coins | length) == 1) | .coins[0] |
  select(.point == $p and .present == true and .first_height == $h and
         .owner == $o and .atoms == $v)'
```

A later spend can make the final check return no match even when the
original receipt is valid. A receipt authenticates an exact signed
transaction. Match the
original bytes and intended outputs before recording a payment. For a
distribution backend, keep a unique business ID per entitlement and
record its chain, transaction and output index atomically. Reconcile
uncertain attempts by their original hash before considering another
payment. For an explorer, preserve both the execution height and the
successor hash with the displayed result. An unavailable proof leaves the
payment status unresolved.

## Discover outputs

Use an independently pinned QNR2 application snapshot. Set SNAPSHOT to
its local path and SNAPSHOT_PIN to the separately recorded lowercase
SHA-256. Use the same manifest, PIN and observer address as above. Stop
any earlier process holding this state directory before reopening it.
Both flags are optional as a pair. A new private state directory also
requires `--init`.

```sh
./qnr2-wallet --experimental --rpc "$RPC" --manifest manifest.bin --pin "$PIN" \
    --state ./wallet-state --snapshot "$SNAPSHOT" --snapshot-pin "$SNAPSHOT_PIN" \
    --listen 127.0.0.1:28700
```

Use the same flags without `--listen` for a single standard input request.
The service builds its owner index at startup. Allow memory for the
complete snapshot, sorted live outputs and 64 bytes per record during
[read-only verification](qnr2-read-only.md). Historical discovery
requires a writable wallet state directory. Only the optional follower
also creates a temporary execution database. Queries read local memory.
No owner lookup goes to the observer. The service still requires the
observer address for ordinary light wallet operations.

Set OWNER to the 32-byte owner ID in lowercase hex. Start without a
cursor. For the next page, keep the owner and minimum height fixed and
pass the returned `next_cursor` as `cursor`. For example, use curl and jq
on the gateway host to inspect the first page and request a second if
one exists.

```sh
set -eu
: "${OWNER:?}" "${SNAPSHOT_PIN:?}"
discover_page() {
  curl --noproxy '*' --fail-with-body --silent --show-error --max-time 25 \
    -H 'Content-Type: application/json' --data-binary "$1" \
    http://127.0.0.1:28700/qnr2/v1/wallet
}
request=$(jq -cn --arg o "$OWNER" '{method:"discover",owner:$o,min_height:"1"}')
page=$(discover_page "$request")
printf '%s' "$page" | jq -e --arg o "$OWNER" --arg pin "$SNAPSHOT_PIN" '
  select(.historical and .owner == $o and .snapshot_sha256 == $pin and .offset == 0)'
cursor=$(printf '%s' "$page" | jq -r '.next_cursor // empty')
if [ -n "$cursor" ]; then
  next=$(printf '%s' "$request" | jq -c --arg c "$cursor" '.cursor = $c')
  discover_page "$next"
fi
```

Before combining pages check the same chain, owner, snapshot digest,
height and successor. Each offset must equal the number of outputs
already collected. Require exactly `total_outputs` distinct points when
the continuation disappears. Totals cover every page and include locked
value. Read them once. No outputs means a successful empty array and
zero totals. An unavailable index, an unmet minimum or an invalid cursor
returns HTTP 422. Restart with a newly pinned snapshot to update results.
A separate stored snapshot checkpoint rejects rollback across restarts.
Without the snapshot file, the wallet still checks its saved successor
and serves the ordinary light methods. A damaged or incomplete checkpoint stops
startup. Preserve a trusted backup of the entire private state directory.

This historical index can be older than a minute. It does not change the
live checkpoint. Verify current inputs using `coins` and review locks
and fees before submitting any spend. Rewards awaiting a claim do not
appear in output totals. A successful claim adds its net output at H
with `first_height` equal to H + 1.

## Follow a snapshot

Stop the earlier gateway. Reopen the same private checkpoint directory
with the same trusted manifest, snapshot and pins. The observer must
retain every block after the snapshot. Only use this mode on the
isolated lab network. Allow temporary disk space for a second execution
tree and memory for historical and changing owner balances.

```sh
./qnr2-wallet --experimental --rpc "$RPC" --manifest manifest.bin --pin "$PIN" \
    --state ./wallet-state --snapshot "$SNAPSHOT" --snapshot-pin "$SNAPSHOT_PIN" \
    --follow --listen 127.0.0.1:28700
```

Use the `discover_page` function above and set OWNER to the desired
lowercase owner ID. Set MIN_HEIGHT to a positive execution height
obtained independently when a payment requires a known minimum.

```sh
request=$(jq -cn --arg o "$OWNER" --arg h "${MIN_HEIGHT:-1}" \
  '{method:"discover_live",owner:$o,min_height:$h}')
page=$(discover_page "$request")
printf '%s' "$page" | jq -e --arg o "$OWNER" --arg pin "$SNAPSHOT_PIN" '
  select(.historical == false and .owner == $o and .offset == 0 and
         .base_snapshot_sha256 == $pin and .base_height and .expires_at)'
successor=$(printf '%s' "$page" | jq -er '.successor')
cursor=$(printf '%s' "$page" | jq -r '.next_cursor // empty')
if [ -n "$cursor" ]; then
  next=$(printf '%s' "$request" | jq -c --arg c "$cursor" --arg s "$successor" \
    '.cursor = $c | .at_successor = $s')
  discover_page "$next"
fi
```

The first page selects one signed target. `height` is the verified
execution height and `successor` identifies its signed header at
height + 1. Use the same page checks as for historical discovery with
`base_snapshot_sha256` and `base_height` identifying the original file.
Treat totals as including locked coins. Check `first_height` and refresh
point proofs before spending. The observer sees block and commit reads.
The owner ID stays local.

A cursor selects the current durable wallet checkpoint. To read another
owner at that checkpoint, send `at_successor` with the same successor
hash and omit the cursor. Finish all pages before `expires_at`, 60 seconds
after the signed time. An advancing status, point proof, transfer preview
or live discovery can invalidate older live pages. On expiry or a changed
checkpoint discard partial results and restart with a fresh first page.
The historical `discover` pages keep using the pinned snapshot.

**Poll regularly.** Each fresh request follows at most 128 new blocks
from the last published live index. A long-running gateway can advance
farther over successive queries. No background job advances the index.
Each command-line invocation or ordinary restart rebuilds from the
original snapshot. A stale starting snapshot is usable within the
128-block gap if the target is fresh. Keep the state directory and
its height floor. For a larger gap use a newer independently pinned
snapshot or check whether the saved progress below is sufficient.

The gateway deadline is 20 seconds per query. A timeout or unavailable
history yields no balance. Retry after a transient failure or use a
newer snapshot if history was pruned. Never treat a failed query as an
empty address. The local index supports up to 262,143 live coins.
It accepts [paged snapshots](qnr2-paged-snapshot.md) with the same
manifest and snapshot pin checks. Reset pagination when changing files.
Permanent transaction IDs can grow throughout the session. A normal
shutdown removes the private temporary database.

### Restart from saved wallet progress

Use this optional [startup replay](../protocol/qnr2-follow.md#resuming-a-saved-checkpoint)
after the gateway has saved a signed live checkpoint. Stop the original
process first. Retain the original manifest, snapshot, independent pins
and private state directory. The observer must still serve the missing
blocks and intermediate commits. No validator material is needed.

```sh
./qnr2-wallet --experimental --rpc "$RPC" --manifest manifest.bin --pin "$PIN" \
    --state ./wallet-state --snapshot "$SNAPSHOT" --snapshot-pin "$SNAPSHOT_PIN" \
    --follow --resume-blocks 512 --listen 127.0.0.1:28700
```

For example, a base at height 1,000 and a saved live height of 1,300
require a startup budget of at least 300. The observer receives
height-specific reads. After loading the snapshot the wallet has
60 seconds to reconstruct the saved view before listening. The saved
height and the historical anchor remain unchanged. A later live request
can reach height 1,428 if it also passes the deadline and freshness
checks. A direct jump from 1,300 to 1,429 would exceed the live limit.
After a successful advance to 1,428 the next request has its own budget.

The budget accepts one decimal value from 1 to 512. Omit it on the
first start, for one-shot requests or to install a new snapshot.
If recovery fails, retry with the same inputs once the observer has
the necessary history. For a larger gap, a pruned block or a target
that keeps expiring, open the same wallet normally with a newer trusted
snapshot. Never delete the checkpoint to bypass an error.

Run the local regression tests from the repository root. The gateway
test uses ephemeral IPv4 loopback ports. It reserves the listener
address through the intermediate blocks. The observer releases it for
the real gateway only when asked for the final replay block.

```sh
go test -race -count=1 -run '^TestResume' ./cmd/qnr2-wallet
go test -race -count=1 -tags=devnet_integration \
  -run '^TestResumeGateway$' ./cmd/qnr2-wallet
```

For a live rehearsal keep the same wallet, observer, initial checkpoint
and 50 payments from the [snapshot test](qnr2-snapshot.md). Continue
polling before the gap reaches 128 blocks. Once the saved height exceeds
the base by more than 128 and at most 512 blocks, capture every live
page at one signed successor. Also capture the historical pages. Stop
the gateway. Record the private checkpoint file digest locally.

1. Restart with a budget one below the saved gap and no observer access.
   Require the budget error. Verify the wallet and snapshot digests.
2. With the observer available, restart using the exact gap. Before a
   fresh query, use `at_successor` to check every still-valid saved page.
   Match the file digests, historical responses and output totals.
   If the signed time expires, restart the rehearsal with fresh evidence.
3. Advance to a newer signed height, then wait for every node to commit
   at least two blocks beyond it. Stop the network. Compare all five
   exports at the new height, including AppHash, results hash, balances
   and fees. Compare the saved height to the observer's retained history.

### Observed restart checks

On one local ARM64 Docker network the gateway used the height 3 file
and followed 50 payments to a saved height of 164. With networking
disabled a startup budget of 160 failed with the budget error. The
exact budget of 161 worked with the observer online. The first local
response arrived 0.940 seconds after starting the container. All seven
saved pages and eight historical pages matched. The wallet file and
base snapshot were unchanged before the next advance. At height 170,
four validators and the observer exported identical files. Each had
50 live outputs, 460 fee atoms credited and 460 burned.

A separate offline test used two pinned snapshots and signed block
history from a 30-minute local run. A disposable wallet fixture set
the saved successor from that history. The gap from execution height
3,375 to 3,887 covered 512 blocks and 26,270 payments. A budget of 511
failed before any block read. Withholding block 3,632 prevented
activation. A clean retry read all 512 blocks and 511 intermediate
commits without a tip request. Replay took 22.191 seconds on one
Apple Silicon host, excluding file loading. All 1,024 outputs across
67 pages matched the independently exported state. The expired saved
successor remained ineligible for a live response. This local fixture
does not measure network latency.

## Rehearse with Docker

Use a disposable Linux guest with Python 3.11+, Docker and the private
172.29.204.0/24 bridge available. Reserve no external ports. Build for
the guest architecture from the repository root. On an Apple Silicon
host with an arm64 Linux guest, set `GOOS=linux GOARCH=arm64` on the
three builds and test compilation. Copy only these four static binaries
and the scripts qnr2_wallet.py and qnr2_live.py to the guest.

```sh
work=$(mktemp -d)
CGO_ENABLED=0 go build -trimpath -o "$work/node" ./cmd/qnr2-node
CGO_ENABLED=0 go build -trimpath -o "$work/load" ./cmd/qnr2-load
CGO_ENABLED=0 go build -trimpath -o "$work/wallet" ./cmd/qnr2-wallet
CGO_ENABLED=0 go test -trimpath -tags devnet_integration -c \
  -o "$work/probe" ./cmd/qnr2-wallet
```

In the guest, from the directory containing those files, run

```sh
python3 -B qnr2_wallet.py --node ./node --load ./load --wallet ./wallet \
  --probe ./probe --evidence ./wallet-run
```

Save the coordinator digest separately before accepting any results.
The gateway container mounts only the public manifest and an empty private
checkpoint directory. Only the first test client receives the disposable
sender seed. A different client reopens the service with the original
checkpoint. Compact validators have no transaction index. Compare one
observer inclusion proof against each of the five signed header pairs.
Verify the post-transfer outpoint proofs as a separate snapshot. Stop the
network, verify the evidence without networking and reopen every ledger.

To recheck the public evidence from the repository on another local CPU,
set PIN to the independently recorded digest. Set EVIDENCE to the absolute
path of the copied wallet-run directory. Use the native Go toolchain.

```sh
QBTC_WALLET_PHASE=offline QBTC_WALLET_PIN="$PIN" \
  QBTC_WALLET_EVIDENCE="$EVIDENCE" \
  go test -tags devnet_integration -count=1 -v -run '^TestWalletDocker$' ./cmd/qnr2-wallet
```

The offline check authenticates the receipt and the supplied coin proofs.
It cannot independently establish that five distinct machines or operators
served the evidence. Restart and resource observations are local records.

## Rehearse discovery across checkpoints

On the private Linux host, build the three commands for that architecture.
Follow the [snapshot rehearsal](qnr2-snapshot.md) and include the wallet.

```sh
CGO_ENABLED=0 go build -trimpath -o "$work/wallet" ./cmd/qnr2-wallet
python3 -B scripts/testnet-docker/qnr2_checkpoint.py \
  --node "$work/node" --load "$work/load" --wallet "$work/wallet" \
  --evidence "$work/discovery"
```

Supply `qnr2_discovery.py` alongside the checkpoint scripts. The live
wallet connects to the observer on the internal bridge. It follows the
pre-transfer base to one fresh signed state after all 50 payments.
Every page opens a new wallet process with the same private checkpoint
directory. Check all four owners and an empty address at that successor.
After shutdown, match the application and results hashes to an independent
observer export at the same height. See `summary.json` under `follow`.
Read that export offline with `discover` and compare the successor
hash, signed time and every page, including the empty address.

The historical wallet uses a separate directory with networking disabled.
Neither wallet mounts seeds, validator homes or node databases.
For each of four owners the
checker independently derives all 50 grant IDs, subsequent transfer IDs,
amounts, first heights and aggregate totals at each height. The fixture
moves from 50 grants on one owner to 17, 17 and 16 outputs on the others.
It also checks a partially spent height in between, then rejects the old
base on reopen. The resulting `summary.json` contains the per-owner page
counts, output counts and atom balances. The fixture uses single-output
transfers. The Go tests exercise numeric multi-output ordering, historical
signatures, locks and signed membership proofs.

### Observed local checks

A fresh Docker rehearsal confirmed 50 transfers with four validators
and an archival observer. The follower advanced from execution height
3 to 15. The independently exported checkpoint at height 15 agreed on
the successor, signed time, AppHash and results hash. The four owners
had 0, 17, 17 and 16 outputs across six pages. A separate empty owner
also returned no outputs.

In a separate offline exercise the same indexing code processed
6,133 transfers from 64 archived signed blocks after height 3,387.
At height 3,451 all 1,024 live outputs and 67 pages, including the
empty owner, matched a full snapshot. The historical base stayed
unchanged. The wallet correctly rejected the old checkpoint as a
fresh response. This exercise measures replay and indexing only.
