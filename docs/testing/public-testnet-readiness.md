# QBTC public testnet readiness

This record covers the fixed four-validator testnet candidate. It records local and CI evidence and the requirements for an independent deployment. Status remains pending public activation.

## Package and provenance

Candidate version `v0.1.0-testnet.2` and reviewed source commit `bc5402ca508064b11baa6020dff7ad06b5d8cdda`.
[GitHub candidate workflow](https://github.com/qubitcdev-code/QBTC/actions/runs/48011782419) and [build provenance](https://github.com/qubitcdev-code/QBTC/actions/runs/48011782419/job/147295628206).

| Platform | Verified archive SHA-256 | Native run and artifact |
| --- | --- | --- |
| linux-amd64 | `10f8d9a11fd196a3155130092691e562bda2fef7d4eed20c0ff94fa4f6c74095` | [Native rehearsal](https://github.com/qubitcdev-code/QBTC/actions/runs/48011782419/job/147291199391) and [artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48011782419/artifacts/16146060831) |
| darwin-arm64 | `bf9758cf9f1df82bc720a7a2fff4702d9e0adbc7b3bf00dfe9b252e90b5b7e53` | [Native rehearsal](https://github.com/qubitcdev-code/QBTC/actions/runs/48011782419/job/147291198947) and [artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48011782419/artifacts/16145329711) |

To obtain the candidate during the rehearsal, follow the [download and verification commands](testnet-package.md#verify-and-extract-a-candidate) with run ID `48011782419`. The Actions artifact names are `qbtc-node-v0.1.0-testnet.2-linux-amd64` and `qbtc-node-v0.1.0-testnet.2-darwin-arm64`. Both artifacts are scheduled to expire on January 7, 2027 UTC.

Both local rebuilds match the signed archive digests. The two native rehearsals ran on separate disposable networks and each burned 100000000 atomic units.

- linux-amd64, transfer height 5. Transport hash `3aea9375d4d8d2153acd3fe394a287c1890c76b08a1f6f0325d75689d54ebca8`. AppHash `2a2c88e71e7a62595ebc881c8227c9ccfcfc31e8558badbfe103fdd6f247e0dc`. Results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The later observer export and replay also agreed at height 8 with AppHash `903fe2a03ef808b22e76eac3f9fc099dae6c6af10313cd7b25694a6d0e5661f6` and results hash `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`.
- darwin-arm64, transfer height 5. Transport hash `c74c6b0fcf7a5acd2727a55a5720c0739c83828d56e53ebcf0134c705b3be996`. AppHash `6ff06e2295a1fb8dc789de999aabd7a275e0894374d15228598c5014deb4ef77`. Results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The later observer export and replay also agreed at height 10 with AppHash `3013f5c5b9701908a98e973254068783aace703b9ccc363f8d87ed7ffd60ae3d` and results hash `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`.

Use the [package guide](testnet-package.md) to verify and unpack the candidate. The archive contains the English validator, observer, and transfer procedures. Keep the candidate identity and manifest identity together in operator reports.

## Protocol and recovery evidence

| Gate | Status | Reproduction and evidence |
| --- | --- | --- |
| Genesis and cryptography | Pass in the local and CI fixtures | Run `go test ./genesis`, `python3 scripts/check-genesis-vector.py`, and `python3 scripts/check-transaction-vector.py --openssl openssl` with OpenSSL 3.5 or later. The wire version 1 signature was independently verified with OpenSSL 4.1.0. |
| UTXO execution, resource bounds, and determinism | Pass in Ledger CI | Run `go test -race -count=1 ./...`. The targeted tests identify monetary invariants, rejection without mutation, ordered dependencies, alternate witnesses, and durable replay. |
| Transfer, finality, and full state evidence | Pass on Linux amd64 and macOS arm64 | The candidate CI log records the transport hash, execution height, block commitments, outputs, and burned fees. The observer guide gives the commands for replay and full-snapshot verification. |
| Four-validator availability and quorum | Pass in the local full-duration matrix | [Matrix reproduction command](devnet-quorum-matrix.md) and [recorded results for all ten combinations](https://github.com/qubitcdev-code/QBTC/commit/fb0f60ce36d82c17dd98519f76bc5778e28f4522). The six pairs each used a 10-second drain and a 60-second observation window. |
| Process crash and durable initialization | Pass in Ledger CI | [Crash coverage and reports](https://github.com/qubitcdev-code/QBTC/pull/21). The process tests cover four block interruption boundaries and a durable height-zero restart. The bbolt tests exercise interruption during the initialization write. |
| External operator rehearsal | Pending | Use a verified candidate on independent hosts. Record the agreed manifest identity, reachability, observer sync, and an authenticated transfer receipt. |
| Deployed workload measurements | Pending | Record confirmation latency, serialized commit size, signature verification time, CPU and memory, and catch-up observations on the same external deployment. Use the [deployment measurement procedure](testnet-deployment-measurements.md) and record workload, hardware, software version, and elapsed time alongside the results. |

## Independent operator inputs

1. Obtain the four public ML-DSA-65 validator keys, P2P node IDs, and reachable endpoints from the operators. Each operator keeps its own key and signing state.
2. Agree on one manifest and its canonical network ID and publish the manifest digest through the agreed distribution channel. Include funding for a disposable transfer wallet.
3. Have an independent operator verify the candidate, start an observer with a fresh home, and confirm that its chain ID and signed hashes match the agreed network.
4. Submit one test transfer. Record its body ID, transport hash, execution height, block hash, AppHash, results hash, recipient and change outputs, and fee. Capture the signed successor and use the [transfer evidence collector](testnet-transfer.md#record-the-independent-rehearsal-evidence) to check the receipt and fee delta through a separate observer.
5. Record PASS, FAIL, or PENDING for the external gates with links to reproducible artifacts. Establish a release and activation decision after the required records are complete.

Track operator readiness in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).
