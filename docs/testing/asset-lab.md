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

Supply a fresh test wallet's public owner ID as 64 lowercase hex characters.
For two funded owners, set OWNER_IDS to two distinct IDs separated by a comma.
Each receives 100 test QBTC atoms in the order
specified. Keep wallet and validator material outside the checkout.

```sh
LAB="$(mktemp -d)"
go build -o "$LAB/qbtc-assetlab" ./cmd/qbtc-assetlab
"$LAB/qbtc-assetlab" init --experimental --root "$LAB/network" \
  --owner "${OWNER_IDS:?set public test owner IDs}" --port-base 28656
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
IDs and fees in execution order through H. The full history is required,
and replay time grows with the requested height.
