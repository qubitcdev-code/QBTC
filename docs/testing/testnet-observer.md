# QBTC testnet observer

The observer uses a dedicated node home and a trusted QBTC genesis manifest. It connects to explicit peers and replays blocks from genesis. Its P2P identity and ledger persist across restart. It never loads a validator key or signs consensus votes and proposals.

## Configure the observer

Run the commands from the verified archive root using its `qbtc-node` executable. From a source checkout, run `go build -trimpath -o qbtc-node ./cmd/qbtc-node` at the repository root before following the same commands.

```sh
mkdir -p observer/config
./qbtc-node genesis --manifest testnet-manifest.json > observer/config/genesis.json
```

Use the manifest distributed by the testnet organizers. Verify its identity against a trusted copy or published digest before starting the observer. The network ID derives from the canonical manifest. Keep `observer/config/node_key.json` private and preserve the node home across restarts.

## Start and verify

Replace the example peer with an operator-supplied P2P node ID and address. The observer dials the supplied peers. These examples set its RPC listener to `127.0.0.1:27657` so it can run beside a reference node on the default RPC port, `26657`.

```sh
./qbtc-node start --home observer --peers NODE_ID@HOST:26656 --rpc-listen 127.0.0.1:27657
curl --fail http://127.0.0.1:27657/status
```

Status reports the P2P identity, network, latest block height, and whether the node is catching up. Use `--rpc-listen` or `--p2p-listen` to choose alternate IP addresses and ports. Keep RPC on loopback unless the listener is intentionally managed for remote access.

To verify execution at height H, wait until the observer has the signed block at H+1. Supply the trusted manifest and a CometBFT RPC endpoint. To verify a transfer, supply its CometBFT transaction hash as 64 hexadecimal digits and set `--height` to its inclusion height.

```sh
./qbtc-node verify --manifest testnet-manifest.json \
  --rpc http://127.0.0.1:27657 --height 12 --tx-hash TRANSACTION_HASH
```

The verifier checks the signed headers against the fixed validator set, replays the ordered transactions in an independent temporary ledger, and checks the state and result hashes against the signed successor. It reports the authenticated execution height, block hash, application hash, results hash, and matching transaction hash when requested. The RPC endpoint supplies data. The trusted manifest determines which validator signatures the verifier accepts.

When the endpoint provides a transaction index, `verify --tx-hash HASH` can look up the inclusion height. Replay independently authenticates the indexed result. Use `--owner-id OWNER_ID` to include that owner's unspent outputs at the verified height. See the [test transfer guide](testnet-transfer.md) for a complete example.

Stop with Ctrl-C or SIGTERM and rerun the same startup command to resume. The listener addresses can change across restarts. The stored genesis and P2P key belong to the chosen node home.

## Verify a complete state snapshot

The snapshot verifier authenticates a diagnostic state export using block H, its committed successor at H+1, and the ordered execution results. This route checks the full UTXO set without replaying earlier blocks. The replay command above offers a second way to verify the same execution height.

Capture the latest snapshot once, preserving the execution height in the record. This example uses Python and `jq`.

```sh
rpc=http://127.0.0.1:27657
curl --fail --silent --show-error "$rpc/abci_query?path=%22%2Fstate%22" |
  jq -er 'select(.result.response.code == null or .result.response.code == 0) | .result.response.value' |
  python3 -c 'import base64,sys; sys.stdout.buffer.write(base64.b64decode(sys.stdin.read()))' > snapshot.json
height=$(jq -er '.execution_height | select(. > 0)' snapshot.json)
```

After block H+1 is signed, verify the captured snapshot against the trusted manifest. The endpoint must retain block H and its results.

```sh
./qbtc-node verify-snapshot --manifest testnet-manifest.json --rpc "$rpc" --snapshot snapshot.json
./qbtc-node verify --manifest testnet-manifest.json --rpc "$rpc" --height "$height"
```

The two receipts report the same execution height, block hash, AppHash, results hash, and burned fees. After verification, inspect the snapshot's `utxos` list to check a particular outpoint or owner's outputs. The local snapshot input has an 8 MiB size limit in this version.
