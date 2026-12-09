# QBTC public testnet readiness

For the current 18-decimal candidate, use the [wire v2 readiness record](public-testnet-readiness-v2.md) for the signed package, local evidence, and pending external operator inputs.

The record below preserves the wire v1 candidate evidence. Match the release record to the wire version and package you are verifying.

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

Use the [package guide](testnet-package.md) to verify and unpack the candidate. Use the archive's English validator, observer, and transfer procedures for its wire v1 binary. Keep the candidate identity and manifest identity together in operator reports.

## Protocol and recovery evidence

Run wire v1 reproductions from the source revision named in the respective candidate or test record.

| Gate | Status | Reproduction and evidence |
| --- | --- | --- |
| Genesis and cryptography | Pass in the local and CI fixtures | Run `go test ./genesis`, `python3 scripts/check-genesis-vector.py`, and `python3 scripts/check-transaction-vector.py --openssl openssl` with OpenSSL 3.5 or later. The wire version 1 signature was independently verified with OpenSSL 4.1.0. |
| UTXO execution, resource bounds, and determinism | Pass in Ledger CI | Run `go test -race -count=1 ./...`. The targeted tests identify monetary invariants, rejection without mutation, ordered dependencies, alternate witnesses, and durable replay. |
| Transfer, finality, and full state evidence | Pass on Linux amd64 and macOS arm64 | The candidate CI log records the transport hash, execution height, block commitments, outputs, and burned fees. The observer guide gives the commands for replay and full-snapshot verification. |
| Four-validator availability and quorum | Pass in the local full-duration matrix | [Matrix reproduction command](https://github.com/qubitcdev-code/QBTC/blob/cc9fd9d4f32007771ae379765e57e35f76b82988/docs/testing/devnet-quorum-matrix.md) and [recorded results for all ten combinations](https://github.com/qubitcdev-code/QBTC/commit/fb0f60ce36d82c17dd98519f76bc5778e28f4522). The six pairs each used a 10-second drain and a 60-second observation window. |
| Process crash and durable initialization | Pass in Ledger CI | [Crash coverage and reports](https://github.com/qubitcdev-code/QBTC/pull/21). The process tests cover four block interruption boundaries and a durable height-zero restart. The bbolt tests exercise interruption during the initialization write. |
| External operator rehearsal | Pending | Use a verified candidate on independent hosts. Record the agreed manifest identity, reachability, observer sync, and an authenticated transfer receipt. |
| Deployed workload measurements | Pending | Record confirmation latency, serialized commit size, signature verification time, CPU and memory, and catch-up observations on the same external deployment. Use the [deployment measurement procedure](https://github.com/qubitcdev-code/QBTC/blob/cc9fd9d4f32007771ae379765e57e35f76b82988/docs/testing/testnet-deployment-measurements.md) and record workload, hardware, software version, and elapsed time alongside the results. |

## Local rolling upgrade and workload evidence

The local Apple Silicon archive for `v0.1.0-testnet.3` came from reviewed revision `cc9fd9d4f32007771ae379765e57e35f76b82988` and has SHA-256 `5a53076704ad467300cd056b353fe46d5ab8a0f5d0ab894d425b8f921e4b8794`. The hosted macOS ARM64 job was canceled before a runner accepted it, so the [v0.1.0-testnet.3 workflow](https://github.com/qubitcdev-code/QBTC/actions/runs/48090343609/attempts/2) did not attest both archives. The package and provenance section above identifies the signed draft candidate.

During the local rolling upgrade, one validator at a time stopped and restarted with its existing genesis, ledger, and signing state. While each validator was offline, the other three signed a new transfer block and its successor. The four transfer heights were 9607, 9615, 9622, and 9630. At execution height 9633, the four validators returned snapshots verified against the signed successor with AppHash `d591e9b631610eefd07b8bd4a006f98fa348fcd2c68bb4ebef9b705052b03ac1`. The four transfers spent 4000000 atomic units in payments and burned 40000 atomic units in fees.

Each 30-minute workload ran four validators on one Apple M1 Max host, with eight funded payer wallets and two recipients. Submit one transfer every two seconds and two additional transfers every 30 seconds. Cycle through payment amounts from 1000000 to 9000000 atomic units and fees of 0, 25000, 50000, and 75000 atomic units across the payer wallets. Restart one validator at elapsed minutes 6, 12, 18, and 24. Keep each stopped validator offline for about 12 seconds and wait for it to recover before stopping the next one. Both runs confirmed all 1018 planned transfers, comprising 900 steady transfers and 118 burst transfers. Verify the final snapshots against a signed successor at the same execution height and reconcile every output and the fee total with the accepted workload.

Time from the start of each submission until observation of its committed successor, including RPC and polling time. Sample process CPU and resident memory every five seconds, using the elapsed CPU time deltas to express CPU as a share of one core. Count process log bytes in the same 30-minute windows. The earlier run used a fresh disposable fixture while the later run used an established local ledger, so measured differences reflect both environments.

| Observation | v0.1.0-testnet.2 fresh fixture | v0.1.0-testnet.3 upgraded ledger |
| --- | --- | --- |
| Confirmation latency p50 | 2.55 s | 2.51 s |
| Confirmation latency p95 | 3.15 s | 2.99 s |
| Confirmation latency p99 | 6.76 s | 6.23 s |
| Per-validator CPU p95 | 6.97–7.37% of one core | 3.92–4.31% of one core |
| Highest sampled resident memory per validator | 110.9 MiB | 125.9 MiB |
| Four-validator log growth | 4006371240 bytes | 8407919 bytes |
| Final AppHash verification height | 1358 | 12585 |
| Workload fees burned | 38175000 atomic units | 38175000 atomic units |

The earlier workload used manifest file SHA-256 `ad258470692064e10b1bb781329c81781d3eb95442b1c03757258dcc7e410ee4` and produced AppHash `bcc19157d4901fd0c601e33d859e918d5b357014f8faa7626935beea088af360` at the final audit height. The upgraded ledger used manifest file SHA-256 `8851359433c9c720b59686eda843cc397fe5373c45d397e058194adc1d2b3e13`. Its four snapshots agreed on 1034 outputs and AppHash `6b9b63cf77fde4ff0117ddb2ea116307346b520a76bc4bc659cc2122da0bfe18` at height 12585. Unspent balances totaled 9961675000 atomic units and cumulative burned fees totaled 38325000 atomic units, reconciling to the genesis supply of 10000000000 atomic units.

The external operator rehearsal and public deployment measurements in the gate table remain pending.

## Independent operator inputs

1. Obtain the four public ML-DSA-65 validator keys, P2P node IDs, and reachable endpoints from the operators. Each operator keeps its own key and signing state.
2. Agree on one manifest and its canonical network ID and publish the manifest digest through the agreed distribution channel. Include funding for a disposable transfer wallet.
3. Have an independent operator verify the candidate, start an observer with a fresh home, and confirm that its chain ID and signed hashes match the agreed network.
4. Submit one test transfer. Record its body ID, transport hash, execution height, block hash, AppHash, results hash, recipient and change outputs, and fee. Capture the signed successor and use the [transfer evidence collector](https://github.com/qubitcdev-code/QBTC/blob/cc9fd9d4f32007771ae379765e57e35f76b82988/docs/testing/testnet-transfer.md#record-the-independent-rehearsal-evidence) to check the receipt and fee delta through a separate observer.
5. Record PASS, FAIL, or PENDING for the external gates with links to reproducible artifacts. Establish a release and activation decision after the required records are complete.

Track operator readiness in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).
