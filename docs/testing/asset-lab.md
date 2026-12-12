# Local QAL1 engine rehearsal

This development executable implements the node lifecycle for the
[asset experiment](../protocol/asset-experiment.md). It is excluded from
ordinary node packages. It serves RPC and P2P on IPv4 loopback only.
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
port. It replays every block through H, checks transaction results and
authenticates the state against the signed successor. Reuse the same genesis
and height when comparing endpoints. No partial report is printed on a
verification failure.

The JSON report uses lowercase hexadecimal identifiers. Heights and
zero-based transaction indices are integers. Amounts are decimal strings.
`native_supply` is the genesis amount in atoms, including the amount later
burned. `burned` is cumulative. `assets` maps asset IDs to issued units.
`owners` contains only owners with live outputs. `transactions` lists body
IDs, transport hashes and fees in execution order through H. The full history is required,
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
