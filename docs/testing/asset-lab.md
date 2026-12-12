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
genesis. This test uses empty blocks. It does not establish transaction
finality, asset economics or cross-host availability.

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
