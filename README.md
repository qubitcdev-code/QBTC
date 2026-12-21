# QBTC

Bitcoin-inspired. Quantum-resistant. Powered by Proof of Stake.

QBTC is an early-stage Layer 1 blockchain project exploring Bitcoin-inspired UTXO accounting, post-quantum transaction authorization, and Proof of Stake consensus.

## Project status

The repository contains the devnet specification, the Go UTXO ledger, and a four-validator CometBFT integration test with independent finality and execution checks.

## Proposed architecture

- UTXO-based transfers with deterministic validation and persistent state.
- ML-DSA-65 signatures for transaction authorization and validator consensus messages.
- Stake-weighted Byzantine fault tolerant consensus, initially researched with four equal-weight local validators.
- Versioned protocol rules and a public proposal process for future changes.

These are design goals subject to specification, implementation, review, and testing. Public-network staking and activation rules remain open.

## Planned mainnet supply

[QIP 161](docs/protocol/mainnet-issuance.md) records a lifetime issuance cap of **21,000,000 QBTC** and a **100-year issuance window** starting at mainnet genesis. One QBTC equals 10^18 atoms. Genesis issuance counts against the global cap and the corresponding budgets.

| Allocation | Budget (QBTC) | Share |
| --- | ---: | ---: |
| Community airdrop | 10,000,000 | 47.62% |
| Proof of Stake security rewards | 6,000,000 | 28.57% |
| Ecosystem treasury | 2,000,000 | 9.52% |
| Core contributors | 2,000,000 | 9.52% |
| Unissued reserve | 1,000,000 | 4.76% |
| Total cap | 21,000,000 | 100% |

The community airdrop and PoS security rewards together account for 76.19% of the cap. The community budget includes 9,500,000 QBTC for mining with eligible direct referral points and 500,000 QBTC for quizzes. Shares are rounded independently. The reserve requires a public protocol upgrade within the original cap and window.

This plan does not activate mainnet issuance or change existing test networks. Reward timing, vesting and historical claim rules remain under review.

## Initial development milestone

1. [Specify the transaction format, signature domains, UTXO rules, and genesis configuration](docs/protocol/devnet-v2.md).
2. Implement and exercise the single-node ledger.
3. Run four independent local validator processes with equal configured voting power.
4. Confirm a signed transfer and independently verify its commit signatures.
5. Test one-node failure, loss of quorum, recovery, and agreement on block and application-state hashes.

[QIP 144](docs/protocol/asset-experiment.md) proposes an isolated fixed-supply asset experiment. Its fixtures are for protocol review only. Ordinary nodes continue to use wire v2.

The first local milestone uses a fixed validator set. Dynamic staking, validator admission and exit, and slashing require additional protocol work.

Wire v2 uses 18 decimal places and fresh node homes. Use the corresponding [wire v1 specification](docs/protocol/devnet-v0.1.md) and v1 binary to verify earlier devnet history.

## Single-node ledger

The Go package takes a network ID and ordered allocations from a trusted, already validated genesis manifest. It supports height-zero initialization, committed-state transaction checks, ordered proposal preparation and validation, atomic execution of decided blocks, and replay of the latest durable block. The caller supplies the decided block hash. The ledger stores the state commitment and success count needed to reconstruct the transaction results. Callers supply proposal budgets in raw transaction bytes. After an uncertain storage commit, close and reopen the ledger to validate and sync the recovered state before serving queries or replaying a block.

Use Go 1.25 or later on macOS or Linux with a local filesystem. Run the following from the repository root.

```sh
go test ./...
go test -race ./...
go vet ./...
go mod verify
python3 scripts/check-transaction-vector.py
sh scripts/test-storage-faults.sh
```

The fault tests use a disposable copy of the pinned bbolt module to exercise interruption after dirty pages and after the metadata page have been written. They also verify that an I/O failure prevents reads and retries on the affected ledger until it is reopened.

The [wire version 2 transfer vector](testdata/transfer-v2.json) contains disposable test seeds, packed keys, signing inputs, the deterministic signature, full transaction bytes, and expected state commitments. The Go test regenerates and applies the vector. The Python script independently checks encoding and hashes. To verify the signature with OpenSSL 3.5 or later, run `python3 scripts/check-transaction-vector.py --openssl openssl`.

The tests cover the 100-QBTC genesis transfer, zero-fee dependent transactions, exact identifiers and state hashes, transaction and proposal rejection, and process-exit recovery. The ABCI adapter accounts for CometBFT protobuf proposal overhead and publishes ledger changes only after its durable Commit.

The [state commitment baseline](docs/testing/state-commitment-baseline.md) measures ledger scaling and reproduces an isolated incremental state proof experiment.

## Devnet genesis

The `genesis` package validates the [devnet manifest](genesis/testdata/devnet-v2.json) and derives the QBTC network ID from RFC 8785 canonical JSON. It builds a CometBFT v0.40.1 genesis document and validates supplied engine genesis JSON before the engine can fill defaults. Consensus parameters use CometBFT JSON encoding, including decimal strings for 64-bit integers. The version 2 engine genesis uses an empty `app_hash` because `InitChain` returns the first application hash.

Run `go test ./genesis` and `python3 scripts/check-genesis-vector.py` to verify the fixture, canonical bytes, validator addresses, exact genesis outpoints, and initial application hash. The four validator seeds in the Go tests are disposable and distinct from the transfer test seeds. The transaction vector uses its own test network ID.

Generate a CometBFT genesis document from a validated QBTC manifest. The bundled manifest is for local development. Operators joining a shared testnet must use the manifest agreed for that network.

```sh
go run ./cmd/qbtc-node genesis --manifest genesis/testdata/devnet-v2.json > /tmp/qbtc-devnet-genesis.json
```

Use the [observer guide](docs/testing/testnet-observer.md) to start a non-signing node, synchronize from genesis, and independently verify its signed history.
Use the [validator guide](docs/testing/testnet-validator.md) to provision four fixed-set validator identities and start them from one shared manifest.
Use the [test transfer guide](docs/testing/testnet-transfer.md) to create disposable wallets, send a transfer, and verify the confirmed outputs through an observer.

Use the [testnet package guide](docs/testing/testnet-package.md) to verify or rebuild a versioned operator candidate. The [public testnet readiness record](docs/testing/public-testnet-readiness.md) tracks the evidence and remaining operator inputs.

## Local four-validator devnet

### Verified wallet balance

Build the client from this checkout. The signed testnet.11 node can serve the RPC requests, but its older CLI does not include `balance`, `preview`, `receipt` or `explorer`. Use the matching source revision when running integration tests against an archived binary. Use a trusted manifest and the public owner ID from `wallet-init`. Set `height` to a positive execution height with a committed successor available from the observer.

```sh
go build -o ./qbtc-node ./cmd/qbtc-node
./qbtc-node balance --manifest "$manifest" --owner-id "$owner" \
  --height "$height" --rpc "$observer_rpc"
```

The command replays the chain from genesis through the selected height and checks the signed successor before printing JSON. It requires full history and can take longer as the chain grows. Compare `chain_id`, `execution_height` and `app_hash` when checking multiple endpoints. The result describes confirmed outputs at that height. Later spends and pending transactions can change what is available to spend.

Read `balance_atomic` and `balance_qbtc` as exact decimal strings. For example, one atomic unit is `0.000000000000000001` QBTC. The receipt includes the public owner ID, `unspent_count` and `unspent_outputs` sorted by transaction ID and output index. An owner with no outputs has a zero balance and an empty list. No wallet file is required.

### Preview a transfer

Use the same manifest, owner, observer and execution height as for balance verification. Set `recipient` to the destination owner ID. This example sends 25 QBTC with an explicit one-atom fee.

```sh
./qbtc-node preview --manifest "$manifest" --owner-id "$owner" \
  --height "$height" --rpc "$observer_rpc" --to "$recipient" \
  --amount 25000000000000000000 --fee 1
```

Both amounts are atomic integers. The fee is mandatory and may be zero. The preview reports the supplied fee, without estimating network fees. Check the chain, height, AppHash, owner and destination. The exact `_atomic` and `_qbtc` strings satisfy `cost = amount + fee` and `input_total = cost + change`. Change goes to the sender.

Selection prefers the smallest single output covering the cost. Otherwise it takes the largest outputs first, up to 16. Equal values use ascending transaction ID and numeric output index. Pass each entry in `inputs` to `send` as a separate `--input` in the listed order, using the same recipient, amount and fee. Preview uses no wallet file, reserves no funds and broadcasts nothing. It describes historical state. Recheck before signing and refresh the preview if any input has been spent.

### Verify a transfer receipt

Save the `transaction_hash` returned by `send`. Admission alone does not prove inclusion. Once the observer has the inclusion block and its signed successor, use the transport hash to verify the payment.

```sh
./qbtc-node receipt --manifest "$manifest" --rpc "$observer_rpc" \
  --tx-hash "$transaction_hash"
```

If the observer lacks a transaction index, add `--height` with the inclusion height. The index provides only a hint. The client replays from genesis, checks the signed successor and matches the transaction hash before printing JSON. It requires full history and temporarily retains the pre-block UTXO set. A failed lookup leaves the payment unconfirmed locally. Check again before retrying a transfer.

Compare `transaction_id` with the body ID from `send`. Check the original ordered `inputs` and `outputs` against the intended owners and amounts, even if an output has since been spent. The receipt does not label outputs as payment or change. Values use exact decimal strings. The individual `fee_atomic` equals `input_total_atomic` minus `output_total_atomic`. The `burned_fees` field is cumulative through the entire block in atomic units. Compare `chain_id`, `execution_height`, `block_hash`, `app_hash` and `results_hash` across nodes.

### Browse verified history offline

Build the client from this checkout. Choose an execution height whose signed successor is available on a full-history observer. Use a new output filename on a local filesystem that supports hard links.

```sh
./qbtc-node explorer --manifest "$manifest" --rpc "$observer_rpc" \
  --height "$height" --out "qbtc-$height.html"
```

Open the resulting HTML file in a browser with JavaScript enabled. Search by block height, transaction ID, transport hash or owner ID. Each input debits its previous owner and each output credits its new owner, including change. Balances reflect unspent outputs at the export height. The report includes public activity for all owners. It requires no wallet, server or internet connection to browse.

Export replays from genesis and checks each signed successor. It reconciles the reconstructed unspent outputs and cumulative fees with the final ledger before creating the destination. Verification happens at export time. The HTML file is an unsigned snapshot, so open only trusted local exports. To refresh, run the command again with a newer height and a fresh path. Existing files are never replaced.

This local testnet tool supports heights 1 through 10,000 and up to 100,000 combined genesis, input and output records. Replay needs temporary ledger space. Both the exporter and browser keep the report in memory. Use a smaller height if the report grows too large.

### Read-only health check

From this checkout, use Python 3.9 or later, a [verified node binary](docs/testing/testnet-package.md) with `verify-snapshot` support (tested with `v0.2.0-testnet.11`), and the trusted manifest for the running network. Substitute the four local RPC addresses. For the [Docker fixture](docs/testing/devnet-v2-docker.md), run inside the Linux host using the RPC URLs from `nodes.json` and the bootstrap's `manifest.json`. Keep RPC private.

```sh
python3 scripts/check-local-testnet.py --bin /path/to/qbtc-node \
  --manifest /path/to/testnet-manifest.json --timeout 30 \
  http://127.0.0.1:26657 http://127.0.0.1:26667 \
  http://127.0.0.1:26677 http://127.0.0.1:26687
```

Exit zero requires four distinct synchronized nodes reporting the genesis validator set, identical snapshots at or above the highest initial tip, and progress on every endpoint to a signed successor. Each endpoint must pass snapshot verification. The JSON `receipt` includes the common execution height, block hash, AppHash, results hash, cumulative burned fees in atomic units and unspent output count. The check uses temporary storage, reads no wallet or signer files, and sends no transactions.

On failure, inspect the JSON `error` and retry after recovery. A single offline endpoint fails this check even if the remaining three keep finalizing blocks. The timeout controls polling and verifier calls in seconds. Use trusted local RPC servers since socket timeouts apply per operation. Status identities are self-reported. A valid quorum proof does not demonstrate that every validator voted or that operators are independent.

Run `python3 -B scripts/test_local_testnet.py` for offline regression tests.

### Integration tests

Run the integration tests locally on a host that permits loopback sockets.

```sh
go test -race -tags=devnet_integration -run '^(TestFourValidators|TestCommitCrashRecovery|TestGenesisCrashRecovery)$' -count=1 -timeout=4m -v ./devnet
```

The test starts four independent CometBFT processes with disposable keys, separate temporary data directories, and loopback RPC and peer connections. It verifies signed transfer inclusion, independently replays committed blocks, and checks the application hash and ordered result commitment against the signed successor header. The test also checks progress with one validator offline, a short two-validator stall, quorum restoration, catch-up, and a whole-network restart with the original signer state. Failures include validator log output.

`TestCommitCrashRecovery` sends SIGKILL after a decided block is saved and before application execution, after execution and before application commit, after the ledger commits and before its reply, and before CometBFT writes the new consensus state. Each restart recovers the signed state and ordered result commitment, with one transfer and one fee burn. `TestGenesisCrashRecovery` stops a process after height-zero initialization is durable and before the ABCI reply. The restarted validator handshakes at the same genesis state, votes in the network, and participates in confirming a test transfer.

Use the [18-decimal acceptance instructions](docs/testing/devnet-v2-precision.md) for a same-height comparison after binary validator recovery. Use the [four-validator matrix](docs/testing/devnet-quorum-matrix.md) for all individual outages and quorum-loss pairs. The [devnet acceptance plan](docs/testing/devnet-acceptance-v0.1.md) defines the evidence and independent operator gates for the testnet.

## Experimental QNR2 lab

Use [fresh QNR2 homes](docs/testing/qnr2-node.md) on one private host. The lab runs four equal validators and one non-signing observer. It has a separate manifest and state format. Keep the existing wire v2 testnet and its keys separate.

- [Bound recent validator history](docs/testing/qnr2-retention.md) and verify recovery after downtime beyond the retained window. Preserve the archive and plan capacity for the remaining ledger history.
- [Reclaim sealed observer WAL segments](docs/testing/qnr2-sustained.md#observer-wal-rehearsal) at restart. Verify the retained recovery suffix, every archived block and both transaction lookups.
- [Check which retained heights fit a portable snapshot](docs/testing/qnr2-snapshot-window.md) on a stopped home. The newest block with a signed successor can exceed a limit even when earlier heights still fit.
- [Export a paged snapshot](docs/testing/qnr2-paged-snapshot.md) with `--paged` for a larger permanent ID budget. Upgrade readers first. Default exports still use v1 or v2.
- [Export and restore application snapshots](docs/testing/qnr2-snapshot.md) with a signed successor and a bounded local replay. [Inspect a snapshot offline](docs/testing/qnr2-inspection.md) to verify its state and measure unused bytes and live coin slots. Keep signer state and the archival journal separate.
- [Pack execution journals](docs/testing/qnr2-packed-journal.md) on fresh homes with `--packed-journal`. Reopen and replay the complete signed transaction history with an upgraded reader.
- [Measure sustained signed transfers](docs/testing/qnr2-sustained.md) on a disposable Docker bridge. The optional throughput setting changes local block timing. Results describe one test host.
- [Test the 200 TPS target](docs/testing/qnr2-200.md) on a fresh local network. Check the 30-minute run independently of shorter trials, including every rolling minute and the final drain.
- [Run the light wallet](docs/testing/qnr2-wallet.md) against the archive. Pin the manifest separately and verify [outpoint proofs and receipts](docs/protocol/qnr2-wallet.md). The loopback API accepts signed transfers, reports balances for supplied outpoints and optionally [lists historical outputs by owner](docs/protocol/qnr2-owner-index.md) from a verified local snapshot.
- [Refresh owner balances](docs/testing/qnr2-wallet.md#follow-a-snapshot) from that snapshot with the optional `--follow` mode. It verifies and executes up to 128 intervening blocks per request. Use `discover_live` for a fresh signed height and `discover` for the original snapshot.
- [Resume a wallet gateway](docs/testing/qnr2-wallet.md#restart-from-saved-wallet-progress) with `--resume-blocks N` to reconstruct its saved signed height before listening. Startup can replay up to 512 blocks. Live queries keep the same freshness and 128-block limits.

These experiments do not activate a public network or issue mainnet assets.

## Participate

Use Issues for reproducible bugs and scoped proposals, and pull requests for changes. Read [CONTRIBUTING.md](CONTRIBUTING.md), [GOVERNANCE.md](GOVERNANCE.md), and [MAINTAINERS.md](MAINTAINERS.md) before contributing. Follow [SECURITY.md](SECURITY.md) for sensitive vulnerability reports.

Initial maintainer: **qubitc_dev**, GitHub account [@qubitcdev-code](https://github.com/qubitcdev-code).

## License

Original project contributions are licensed under the [MIT License](LICENSE). Third-party code retains its applicable license and attribution requirements.
