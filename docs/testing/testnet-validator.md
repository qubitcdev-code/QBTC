# QBTC testnet validators

The initial testnet uses four equal-weight ML-DSA-65 validators. Each operator provisions one dedicated node home. Keep the private signer, its last signing state, and the independent P2P key in that home. Run one active signer per consensus key.

Use the unpacked candidate binary or build from source.

## Provision identities

Use the same reviewed QBTC node build for all operators.

```sh
go build -trimpath -o qbtc-node ./cmd/qbtc-node
```

```sh
./qbtc-node validator-init --home validator > validator-public.json
```

The command creates `validator/config/node_key.json`, `validator/validator/key.json`, and `validator/validator/state.json`. It publishes only a P2P node ID and a `validator` object containing the consensus public key and voting power. The command refuses to provision over an existing signer directory. An incomplete signer directory requires investigation and recovery from the original files.

Exchange the public JSON and reachable P2P endpoints among operators. Prepare one shared QBTC manifest with the four `validator` objects ordered by lowercase `public_key` and the agreed genesis time, allocations, and consensus parameters. The [repository devnet fixture](https://github.com/qubitcdev-code/QBTC/blob/main/genesis/testdata/devnet-v0.1.json) shows the format. It uses disposable keys and allocations. For a shared testnet, agree on fresh allocation owners and the exact manifest digest before startup.

## Start and restart

Generate the engine genesis from that same reviewed manifest. Replace the example peers with the other operators' P2P IDs and addresses. RPC defaults to a loopback listener.

```sh
./qbtc-node genesis --manifest testnet-manifest.json > validator/config/genesis.json
./qbtc-node start --validator --home validator --peers ID_A@HOST_A:26656,ID_B@HOST_B:26656,ID_C@HOST_C:26656
curl --fail http://127.0.0.1:26657/status
```

The validator command checks that its consensus key is in genesis and that its signer files are complete before opening listeners. For multiple nodes on one host during a disposable rehearsal, assign each node distinct RPC and P2P ports and explicitly use `--allow-duplicate-ip`. Across separate hosts, use the default duplicate-IP checks.

Both validator and observer startup default to info-level logs. Set `--log-level debug` during diagnosis. Debug logs can grow quickly on a busy node. Rotate process logs during long-running deployments.

Stop with Ctrl-C or SIGTERM. Restart with the same home and manifest. Preserve the signing state together with the key and chain data. If the current signing state has been lost or rolled back, keep the signer offline until the operators have established a safe recovery procedure. The node cannot detect a rollback of every local copy made outside the program.

Operators and observers can follow the [observer verification guide](testnet-observer.md) to verify a committed transfer, application hash, and result hash from the shared genesis.
