# QBTC testnet observer

The observer uses a dedicated node home and a trusted QBTC genesis manifest. It connects to explicit peers and replays blocks from genesis. Its P2P identity and ledger persist across restart. It never loads a validator key or signs consensus votes and proposals.

## Build and configure

Use the unpacked candidate binary or build from the repository root with Go 1.25 or later. Run the configuration commands from the directory containing the binary.

```sh
go build -trimpath -o qbtc-node ./cmd/qbtc-node
```

```sh
mkdir -p observer/config
./qbtc-node genesis --manifest testnet-manifest.json > observer/config/genesis.json
```

Use the manifest distributed by the testnet organizers. Verify its identity against a trusted copy or published digest before starting the observer. The network ID derives from the canonical manifest. Keep `observer/config/node_key.json` private and preserve the node home across restarts.

## Start and verify

Replace the example peer with an operator-supplied P2P node ID and address. The observer dials the supplied peers and serves RPC on `127.0.0.1:26657` by default.

```sh
./qbtc-node start --home observer --peers NODE_ID@HOST:26656
curl --fail http://127.0.0.1:26657/status
```

Status reports the P2P identity, network, latest block height, and whether the node is catching up. Use `--rpc-listen` or `--p2p-listen` to choose alternate IP addresses and ports. Keep RPC on loopback unless the listener is intentionally managed for remote access.

To verify execution at height H, wait until the observer has the signed block at H+1. Supply the trusted manifest and a CometBFT RPC endpoint. To verify a transfer, supply its CometBFT transaction hash as 64 hexadecimal digits and set `--height` to its inclusion height.

```sh
./qbtc-node verify --manifest testnet-manifest.json \
  --rpc http://127.0.0.1:26657 --height 12 --tx-hash TRANSACTION_HASH
```

The verifier checks the signed headers against the fixed validator set, replays the ordered transactions in an independent temporary ledger, and checks the state and result hashes against the signed successor. It reports the authenticated execution height, block hash, application hash, results hash, and matching transaction hash when requested. The RPC endpoint supplies data. The trusted manifest determines which validator signatures the verifier accepts.

When the endpoint provides a transaction index, `verify --tx-hash HASH` can look up the inclusion height. Replay independently authenticates the indexed result. Use `--owner-id OWNER_ID` to include that owner's unspent outputs at the verified height. See the [test transfer guide](testnet-transfer.md) for a complete example.

Stop with Ctrl-C or SIGTERM and rerun the same startup command to resume. The listener addresses can change across restarts. The stored genesis and P2P key belong to the chosen node home.
