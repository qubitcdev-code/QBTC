# QBTC public testnet readiness

This record covers the fixed four-validator testnet candidate. It records local and CI evidence and the requirements for an independent deployment. Status remains pending public activation.

## Package and provenance

The signed `v0.1.0-testnet.1` archives were built from reviewed commit `75dc884bf584221e3474743252ab91232fe2cbe8`. The Linux amd64 and macOS arm64 native rehearsals and both attestations passed. [Verified candidate workflow](https://github.com/qubitcdev-code/QBTC/actions/runs/48007992146).

The follow-up `v0.1.0-testnet.2` packages reviewed commit `bc5402ca508064b11baa6020dff7ad06b5d8cdda` and includes complete-snapshot verification. Both archives have been built locally. The packaged macOS rehearsal passed locally. The matching GitHub Linux rehearsal passed, and the macOS job and signing are pending. [Current candidate workflow](https://github.com/qubitcdev-code/QBTC/actions/runs/48011782419).

Use the [package guide](testnet-package.md) to verify and unpack the candidate. The archive contains the English validator, observer, and transfer procedures. Keep the candidate identity and manifest identity together in operator reports.

## Protocol and recovery evidence

| Gate | Status | Reproduction and evidence |
| --- | --- | --- |
| Genesis and cryptography | Pass in the local and CI fixtures | Run `go test ./genesis`, `python3 scripts/check-genesis-vector.py`, and `python3 scripts/check-transaction-vector.py --openssl openssl` with OpenSSL 3.5 or later. The wire version 1 signature was independently verified with OpenSSL 4.1.0. |
| UTXO execution, resource bounds, and determinism | Pass in Ledger CI | Run `go test -race -count=1 ./...`. The targeted tests identify monetary invariants, rejection without mutation, ordered dependencies, alternate witnesses, and durable replay. |
| Transfer, finality, and full state evidence | Pass in PR #23, local candidate rehearsal, and candidate Linux CI | The candidate CI log records the transport hash, execution height, block commitments, outputs, and burned fees. The observer guide gives the commands for replay and full-snapshot verification. |
| Four-validator availability and quorum | Pass in the local full-duration matrix | [Matrix reproduction command](devnet-quorum-matrix.md) and [recorded results for all ten combinations](https://github.com/qubitcdev-code/QBTC/commit/fb0f60ce36d82c17dd98519f76bc5778e28f4522). The six pairs each used a 10-second drain and a 60-second observation window. |
| Process crash and durable initialization | Pass in Ledger CI | [Crash coverage and reports](https://github.com/qubitcdev-code/QBTC/pull/21). The process tests cover four block interruption boundaries and a durable height-zero restart. The bbolt tests exercise interruption during the initialization write. |
| External operator rehearsal | Pending | Use a verified candidate on independent hosts. Record the agreed manifest identity, reachability, observer sync, and an authenticated transfer receipt. |
| Deployed workload measurements | Pending | Record confirmation latency, serialized commit size, signature verification time, CPU and memory, and catch-up observations on the same external deployment. Record workload, hardware, software version, and elapsed time alongside the results. |

## Independent operator inputs

1. Obtain the four public ML-DSA-65 validator keys, P2P node IDs, and reachable endpoints from the operators. Each operator keeps its own key and signing state.
2. Agree on one manifest and its canonical network ID and publish the manifest digest through the agreed distribution channel. Include funding for a disposable transfer wallet.
3. Have an independent operator verify the candidate, start an observer with a fresh home, and confirm that its chain ID and signed hashes match the agreed network.
4. Submit one test transfer. Record its body ID, transport hash, execution height, block hash, AppHash, results hash, recipient and change outputs, and fee. Capture the signed successor and verify the receipt through a separate observer.
5. Record PASS, FAIL, or PENDING for the external gates with links to reproducible artifacts. Establish a release and activation decision after the required records are complete.

Track operator readiness in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).
