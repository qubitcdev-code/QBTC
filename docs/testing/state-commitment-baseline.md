# State commitment baseline

This study measures the devnet ledger and tests an incremental authenticated tree in a separate research module. The [devnet state commitment](../protocol/devnet-v0.1.md#10-application-state-commitment) remains the protocol definition.

## Ledger benchmark

Run this from the repository root on a local filesystem.

```sh
go test -run '^$' -bench '^BenchmarkLedgerScaling$' -benchmem -benchtime=200ms -cpu=1 -count=3 .
```

The fixture seeds a supply-consistent synthetic checkpoint with 1,000, 10,000, or 100,000 live outputs and SHA-256-derived outpoint IDs. The ledger reopens and validates the checkpoint before timing. Each transaction spends one output, creates one output, uses one ML-DSA-65 signature, and preserves the live output count. Signing and fixture creation are outside the timed section. Each timed commit advances height and follows the normal bbolt durability path.

Measured on Apple M1 Max, macOS arm64 and Go 1.25.6 with `GOMAXPROCS=1`. Each cell is the median of three benchmark runs. Allocation figures are cumulative Go heap bytes allocated per operation, reported in MiB.

| Live UTXOs | State hash | Check one transaction | Preview one-transaction block | Commit one-transaction block | Commit allocation |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1,000 | 0.19 ms | 0.26 ms | 0.47 ms | 10.00 ms | 0.69 MiB |
| 10,000 | 2.34 ms | 1.10 ms | 3.58 ms | 13.97 ms | 4.96 MiB |
| 100,000 | 33.58 ms | 10.25 ms | 44.48 ms | 61.86 ms | 39.60 MiB |

`CheckTransaction` reads the entire UTXO bucket even for a single input. `PreviewBlock` also sorts all outpoints when it computes the state hash. `CommitBlock` then repeats execution, clones the UTXO map and compares both maps before writing the changed records and metadata. A tree alone would leave the full-state read and comparison in place.

## Incremental tree experiment

Run the research module independently.

```sh
cd research/statecommitment
go test -v -count=1 .
go test -run '^$' -bench '^BenchmarkIAVLUpdate$' -benchmem -benchtime=200ms -cpu=1 -count=3 .
```

The test builds a versioned tree over namespaced outpoint keys and 41-byte output records. Each update removes one key, inserts one key and saves a new root using GoLevelDB with synchronous writes enabled. It verifies serialized membership and non-membership proofs after reopening the database, checks an earlier version against its original root, and rejects proofs for the wrong root, key or value. Independent databases reproduce the roots from the same ordered changes. [IAVL v1.3.5](https://github.com/cosmos/iavl/releases/tag/v1.3.5) · [ICS 23 Go verifier v0.10.0](https://pkg.go.dev/github.com/cosmos/ics23/go@v0.10.0)

Measured on the same host and with the same benchmark settings. Proof sizes are the serialized ICS 23 messages for one created or spent outpoint at version 2.

| Live UTXOs | Tree update and save | Update allocation | Membership proof | Non-membership proof |
| ---: | ---: | ---: | ---: | ---: |
| 1,000 | 4.87 ms | 0.12 MiB | 588 bytes | 1,079 bytes |
| 10,000 | 4.81 ms | 0.15 MiB | 717 bytes | 1,441 bytes |
| 100,000 | 8.13 ms | 0.33 MiB | 913 bytes | 1,639 bytes |

At 100,000 live UTXOs the three tree runs ranged from 6.72 to 11.65 ms per operation. The proof sizes cover the fixture keys. Set independent limits for adversarial proofs and verify them before allocation or parsing where possible.

The tree benchmark measures key updates, root creation and storage for the tree alone. The ledger benchmark also measures transaction validation, spends, accounting and ledger metadata in bbolt. Both benchmarks use warmed local state and report operation means. End-to-end latency, network throughput, and user fees need separate measurements.

## Proposed follow-up

1. **Prototype key-based execution under the current protocol.** Resolve inputs and check output collisions by key. Track creations and spends in an ordered execution overlay so dependent transactions can spend an earlier output in the same block. Apply only the recorded changes at commit. Compare acceptance, output sets, fees and existing AppHash values against the reference ledger. Measure any remaining full-state commitment work separately.
2. **Compare authenticated stores under the same execution workload.** Carry IAVL forward as a reference candidate. Its root depends on update order, so prescribe an ordering for updates and preserve tree versions across restore. Compare against a keyed sparse tree such as the [Jellyfish Merkle Tree design](https://github.com/penumbra-zone/jmt) if canonical rebuild from key-value records is required. Measure at larger state sizes and include historical retention, pruning, restart and sustained writes.
3. **Specify a versioned commitment before changing consensus.** Bind the tree root to network ID, execution height, protocol version and monetary metadata. Commit ledger updates, proof state and replay metadata atomically, or specify and test a recovery protocol that gives the same guarantee. Test independent replay, activation at a specified boundary, snapshot restore and the existing process-kill cuts. The IAVL experiment uses SHA-256 internally. Review the quantum security target and hash width across the whole proof path before selecting a mainnet design.
4. **Verify proofs against signed headers.** For a claim at execution height H, authenticate the successor header at H+1 and check the versioned commitment, expected network, exact key and value. Add byte and depth limits and negative cases for wrong height, network, namespace and malformed proof. Verify with an independent implementation before any bridge trusts the proofs. Support for the ICS 23 proof format still requires a compatible finality verifier on each connected chain.
