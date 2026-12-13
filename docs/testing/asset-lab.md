# Local QAL1 engine rehearsal

This development executable implements the node lifecycle for the
[asset experiment](../protocol/asset-experiment.md). It is excluded from
ordinary node packages. RPC and P2P use IPv4 loopback by default.
The five processes share a host and an operator.

## Automated rehearsal

Run from the repository root with the pinned Go toolchain.

```sh
go test -race -count=1 -v ./cmd/qbtc-assetlab
```

The test builds a separate executable, provisions fresh temporary homes and
starts four equal-power validators and an observer. It stops node3, checks
a signed block produced during the outage, restarts node3 and requires its
vote on a subsequent commit. Each endpoint must agree on the execution block
and its signed successor commitments. The expected state is replayed from
genesis. The empty-block test and the asset test use separate networks.
The asset test signs and broadcasts an issuance of 1,000 units, transfers
250 units during the outage and returns one unit after the validator votes
again. It requires all five reports to agree byte for byte on 751 and 249
units, 88 and 99 native atoms and 13 burned atoms. Both runs are local.
The temporary test wallets are discarded.

## Manual lifecycle

Create two disposable wallets outside the checkout. These files contain
unencrypted seeds and are exclusive to the experiment. Keep them private.
The shell examples use jq. The two owner IDs receive 100 native atoms each
in the specified order. A single owner ID also works for one-party tests.

```sh
LAB="$(mktemp -d)"
go build -o "$LAB/qbtc-assetlab" ./cmd/qbtc-assetlab
BIN="$LAB/qbtc-assetlab"
A=$("$BIN" wallet-init --experimental --wallet "$LAB/a.wallet" | jq -er .owner_id)
B=$("$BIN" wallet-init --experimental --wallet "$LAB/b.wallet" | jq -er .owner_id)
OWNER_IDS="$A,$B"
"$LAB/qbtc-assetlab" init --experimental --root "$LAB/network" \
  --owner "$OWNER_IDS" --port-base 28656
```

Keep the path printed by `echo "$LAB"`. In five terminals using that same
LAB directory, start one process each with INDEX set to 0 through 4.

```sh
"$LAB/qbtc-assetlab" start --experimental --home "$LAB/network/node${INDEX:?set index}"
```

Node i uses P2P port 28656 + 2i and RPC port 28657 + 2i. Node 4 has no
consensus key. Use SIGTERM or Ctrl-C to stop a process. Run the same start
command with the original home to resume. Initialization refuses an existing
root, including an interrupted attempt. Choose a fresh root for a new network.

Never copy a signer, reset its state, restore an earlier home or substitute
an ordinary node directory. An independent local position file detects
rollback of the individual signing state. Rolling back both files together
or cloning a complete home is outside the protection of this mechanism.

## Authenticate an execution height

Use a trusted copy of the engine genesis. Choose a positive execution height
H with a signed block at H + 1. For example, once block 8 is available:

```sh
"$LAB/qbtc-assetlab" report --experimental \
  --genesis "$LAB/network/node0/config/genesis.json" \
  --rpc http://127.0.0.1:28657 --height 7
```

The command requires only public data and accepts an HTTP loopback IP and
port by default. It replays every block through H, checks transaction results and
authenticates the state against the signed successor. Reuse the same genesis
and height when comparing endpoints. No partial report is printed on a
verification failure.

The JSON report uses lowercase hexadecimal identifiers. Heights and
zero-based transaction indices are integers. Amounts are decimal strings.
`native_supply` is the genesis amount in atoms, including the amount later
burned. `burned` is cumulative. `assets` maps asset IDs to issued units.
`owners` contains only owners with live outputs. `transactions` lists body
IDs, transport hashes and fees in execution order through H. The voters array lists the block voters at H in validator slot order
from the commit embedded at H + 1. The full history is required,
and replay time grows with the requested height.

## Preview and submit

Run these commands in the shell holding LAB, BIN, A and B. Wait for all
five processes to synchronize. Set H to a recent execution height with a
signed successor, for example 7 once block 8 is available.

```sh
H=7
GENESIS="$LAB/network/node0/config/genesis.json"
RPC=http://127.0.0.1:28657
"$BIN" issue --experimental --genesis "$GENESIS" --rpc "$RPC" \
  --wallet "$LAB/a.wallet" --height "$H" --quantity 1000 --fee 10
```

The default preview signs locally to compute the deterministic transaction
ID, asset ID and transport hash. It sends no transaction and reserves no
inputs. Inspect the fee in native atoms, native change, selected inputs and
recipient. To broadcast, repeat the same command with the same wallet,
genesis, height and arguments, adding `--submit`. Check that the returned
IDs match the preview. Copy the confirmed JSON fields `asset` and `height`
to ASSET and H before previewing the transfer.

```sh
"$BIN" transfer --experimental --genesis "$GENESIS" --rpc "$RPC" \
  --wallet "$LAB/a.wallet" --height "$H" --asset "${ASSET:?set asset ID}" \
  --recipient "$B" --quantity 250 --fee 2
```

Repeat with `--submit`. Use the new confirmed height for a reverse transfer
with B's wallet, A as recipient, quantity 1 and fee 1. Only a verified
signed successor yields `confirmed`. The submission and confirmation phase
has a 60-second deadline. An interrupted or uncertain submission may still
execute. Check the transport hash in a fresh authenticated report before
retrying. Repeating an issuance at a newer height can create a different
asset and consume another fee.

Selection uses one smallest sufficient native output. For tokens it prefers
a smallest sufficient single output, otherwise the largest outputs first
up to 16 inputs. Ties use transaction ID bytes then numeric output index.
Use canonical positive integer strings for both quantity and fee.

## Disposable Docker rehearsal

Use a Linux host with Python 3.10 or later, the pinned Go toolchain, rootful
Docker and noninteractive access to `sudo -n docker` and `sudo -n stat`.
The Linux host must be able to reach the internal bridge. On a Mac, run
the Python harness inside a Linux VM. Cross-compile the binary for the
guest architecture and copy it with assets.py and bootstrap.py into the
guest. Use the same clean source revision for all three files.

Choose an unused RFC 1918 IPv4 /24. Only the harness enables the private
addresses in this example. The explicit `--docker-subnet` option on start,
report, issue and transfer selects hosts .10 through .14, with the same
ports as the loopback example. The server binds the exact configured IP.
The flag alone cannot guarantee isolation. Use an internal bridge without
published ports, as the harness does.

Run from a clean checkout on Linux:

```sh
set -eu
test -z "$(git status --porcelain)"
rev=$(git rev-parse HEAD)
work=$(mktemp -d)
CGO_ENABLED=0 go build -trimpath -ldflags "-X main.revision=$rev" \
  -o "$work/lab" ./cmd/qbtc-assetlab
python3 -B scripts/testnet-docker/test_assets.py
python3 -B scripts/testnet-docker/assets.py --binary "$work/lab" \
  --revision "$rev" --subnet 172.28.158.0/24 --evidence "$work/evidence"
```

The harness requires a new evidence directory. It creates a local image
from scratch, one internal network and five containers with individual
bind mounts. The wallets remain on the Linux host. The harness checks the
three votes on the outage transfer, then restores the same container and
waits for its vote on a subsequent block before the return transfer.
All five authenticated final reports must match byte for byte.

- `genesis.json` is the public engine document. `outage.json` and
  `rejoined.json` record authenticated balances and voter addresses.
  `node0.json` through `node4.json` are the final reports.
- `result.json` records the revision label, SHA-256 digests, transaction
  measurements, recovery and per-container JSON log growth in bytes.
  The revision is a build label, not a signed release attestation.
- Each timer starts just before the submit command. Inclusion measures
  first observation through the observer's transaction index. Confirmation
  measures CLI completion after signed successor verification, including
  input selection and replay. Polling and process overhead are included.
  Catch-up is measured from the restart request until the original node
  reaches the recorded target. Vote recovery includes report verification.
- `samples.json` records Docker stats samples. CPU percentages use one
  core as 100 percent. Memory uses Docker's displayed units. These are
  short local observations with a shared host and three payments.

Cleanup removes this run's containers, bridge, image tag and temporary
homes on exit. SIGINT and SIGTERM request cleanup at the next safe
checkpoint. A pending CLI call can delay exit. After an abrupt host loss
or SIGKILL, inspect remaining resources before retrying. Never reuse or
copy a validator home. Keep runtime directories out of the checkout.

## Commit recovery rehearsal

On Linux or macOS run the same integration test as the QAL1 commit recovery job.

```sh
go test -race -tags=devnet_integration -run '^TestAssetCommitRecovery$' -count=1 -timeout=7m -v ./cmd/qbtc-assetlab
```

Each subtest creates a new loopback network with four validators and one
non-signing observer. It interrupts one validator twice, first during
issuance and then during the transfer. Only the integration test child
can pause at these boundaries. The parent checks the process ID, height,
boundary and exact wire transaction before sending SIGKILL. No command-line
fault switches are added to the node.

At the interrupted height H the block store must already contain the signed
block. The expected durable heights before restarting are as follows.

| Boundary | QAL1 ledger | Saved ABCI response | CometBFT state |
| --- | ---: | ---: | ---: |
| After FinalizeBlock returns to the test wrapper | H - 1 | H - 1 | H - 1 |
| After the application commits | H | H | H - 1 |
| Before the matching CometBFT state batch is written | H | H | H - 1 |

The last two cases have equal durable heights. The engine case additionally
requires the pending state batch to match the decided block, AppHash and
ordered results hash. The test inspects database copies and restarts the
original home with its signing state intact. It authenticates the interrupted
height through the signed successor on all five endpoints, rejects duplicate
admission and verifies a subsequent vote by the recovered validator.
The final return transfer must leave 1,000 issued units and 13 burned atoms.
This exercise covers process termination on one host. It does not simulate
loss of power or loss of the validator's persistent storage.
