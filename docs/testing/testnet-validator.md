# QBTC testnet validators

The initial testnet uses four equal-weight ML-DSA-65 validators. Each operator provisions one dedicated node home. Keep the private signer, its last signing state, and the independent P2P key in that home. Run one active signer per consensus key.

Use a node binary that matches the shared manifest protocol. This guide uses wire version 2.

## Provision identities

Use the same verified candidate on all validators. Run the commands from the unpacked archive root, which contains `qbtc-node`. From a source checkout, run `go build -trimpath -o qbtc-node ./cmd/qbtc-node` at the repository root before following the same commands.

```sh
./qbtc-node validator-init --home validator > validator-public.json
```

The command creates `validator/config/node_key.json`, `validator/validator/key.json`, and `validator/validator/state.json`. It publishes only a P2P node ID and a `validator` object containing the consensus public key and voting power. The command refuses to provision over an existing signer directory. An incomplete signer directory requires investigation and recovery from the original files.

Exchange the public JSON and reachable P2P endpoints among operators. Prepare one shared QBTC manifest with the four `validator` objects ordered by lowercase `public_key` and the agreed genesis time, allocations, and consensus parameters. The [repository devnet fixture](../../genesis/testdata/devnet-v2.json) shows the format. It uses disposable keys and allocations. For a shared testnet, agree on fresh allocation owners and the exact manifest digest before startup.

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

## Recover lost chain data with an intact signer

Use this procedure when chain databases are unavailable and the original validator key and **latest durable signing state** are intact. Halt the original signer and keep it offline throughout recovery. If the latest signing state is missing, stale, or uncertain, keep that consensus key offline. A newly initialized state or an older backup is unsafe for a key that has already signed.

1. Prepare a new empty home. Install only the independently verified engine genesis and the original private P2P key in `config/`. Use the same P2P identity and the endpoint agreed with peers. Keep the validator key and its state out of the replacement at this stage.
2. Start the replacement using the same peers and listeners with `qbtc-node start`, omitting `--validator`. It will replay from genesis. Wait until the replacement is out of catch-up and has the signed successor of a live execution checkpoint strictly above the height in the preserved `validator/state.json`.
3. Authenticate that checkpoint locally using `qbtc-node verify` and the approved manifest. Verify the same height against a live peer and compare the block hash, AppHash, and results hash. Follow the [observer guide](testnet-observer.md#start-and-verify). A node may report that it is out of catch-up before it reaches the chosen checkpoint.
4. Stop the replacement. Restore the original `validator/key.json` and latest `validator/state.json` into the new home as private files with mode `0600`. Use the restored key on only this replacement. Start it with `--validator` and confirm its P2P and validator identities. Verify that a later committed block contains its vote.

The procedure requires peers that retain the full chain history and enough live validators to continue committing while the original signer is offline. Keep the original home offline after the replacement resumes signing. Its saved state is now older than the replacement's state.

Operators and observers can follow the [observer verification guide](testnet-observer.md) to verify a committed transfer, application hash, and result hash from the shared genesis.
