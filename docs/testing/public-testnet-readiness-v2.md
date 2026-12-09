# QBTC wire v2 candidate readiness

The current signed wire v2 candidate is `v0.2.0-testnet.3`. The candidate implements 18-decimal amounts and starts from a fresh wire v2 genesis. Use a dedicated data directory. The compatibility boundary is specified in [Devnet v2](../protocol/devnet-v2.md).

## Package identity

| Field | Value |
| --- | --- |
| Reviewed main revision | `62e582e8a5c83ef46c3c2b30e4bc63fd5da81d78` from [PR #39](https://github.com/qubitcdev-code/QBTC/pull/39) |
| Ledger CI | [Main-branch run 48239171203](https://github.com/qubitcdev-code/QBTC/actions/runs/48239171203) |
| Native package rehearsals | [Packaging run 48239395926, attempt 1](https://github.com/qubitcdev-code/QBTC/actions/runs/48239395926/attempts/1) |
| Signed build provenance | [Attestation job 148083999853](https://github.com/qubitcdev-code/QBTC/actions/runs/48239395926/job/148083999853) |

| Target | Attested archive SHA-256 | Actions artifact |
| --- | --- | --- |
| Linux amd64 | `f04d3c432f336a1e92b8eaf7922edda3faa9abd0766c6af35048cd397031e8c1` | [qbtc-node-v0.2.0-testnet.3-linux-amd64](https://github.com/qubitcdev-code/QBTC/actions/runs/48239395926/artifacts/16254011894) |
| macOS arm64 | `71610f6394c48e336db384976eb3bc03ab277f84d7ebe7fa8d1a8c0491ec7160` | [qbtc-node-v0.2.0-testnet.3-darwin-arm64](https://github.com/qubitcdev-code/QBTC/actions/runs/48239395926/artifacts/16253652356) |

Follow the [package guide](testnet-package.md#verify-and-extract-a-candidate) with the version, revision, and run above. Validate the SHA-256 of the inner `.tar` against this table. The published Actions artifact wraps that archive and its checksum. Both artifacts are scheduled to expire on January 8, 2027 UTC. The candidate can be rebuilt using the recorded revision and [rebuild procedure](testnet-package.md#rebuild-the-archive). The local rebuilds matched the attested archive digests, and both retained archives passed offline verification against the cached Sigstore trusted root and the recorded GitHub workflow identity.

## Release gates

| Gate | Status | Evidence or required input |
| --- | --- | --- |
| Package and provenance | Pass | The two native jobs reproduced their target archives and exercised the packaged binary. The attestation job signed both archive digests for the reviewed main revision. |
| Wire v2 amounts and compatibility | Pass for the candidate | Use the [precision acceptance procedure](devnet-v2-precision.md) and the [wire v2 specification](../protocol/devnet-v2.md). The native package exercise includes a 25 QBTC transfer and a one-atomic-unit transfer, with exact fees and balances. |
| Local startup, availability, and recovery | Pass | A single Mac exercised the signed macOS build on loopback and the signed Linux build in Docker. For the Docker procedure and the 30-minute run, see [PR #41](https://github.com/qubitcdev-code/QBTC/pull/41). Use the [quorum matrix](devnet-quorum-matrix.md) for the additional outage cases and the [Ledger CI run](https://github.com/qubitcdev-code/QBTC/actions/runs/48239171203) for crash recovery. |
| Local observer sync, finality, and state | Pass | A fresh non-signing observer verified the two original transfers on the macOS fixture. The separate Docker observer rehearsal below covers a longer signed history. |
| Shared genesis and external operator inputs | Pending | Obtain four public ML-DSA-65 validator keys, P2P node IDs and reachable endpoints, a jointly agreed manifest with its network ID and separately distributed digest, and disposable test-wallet funding. Each operator controls its signing key and state. Follow the [shared genesis assembly guide](testnet-shared-genesis.md) to validate these public inputs. |
| External rehearsal and deployment measurements | Pending | An independent operator must start from the verified candidate and trusted manifest, sync a fresh observer, record the test transfer and signed successor, and reproduce the receipt from a separate RPC endpoint. Record confirmation latency, serialized commit size, CPU and memory, log and data growth, and catch-up time. Follow the [transfer evidence procedure](testnet-transfer.md) and [measurement templates](testnet-deployment-measurements.md). |

Track external prerequisites in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24). The local results cover one physical host. Public activation and release tagging require separate decisions.

## Docker checkpoint and observer rehearsal

The signed Linux amd64 build confirmed 1,018 transfers in the 30-minute local run. It continued finalizing transfers through each of four sequential validator restarts. All four validators produced identical state exports at execution height 5278. A fresh non-signing container on the private bridge synced from the same manifest and independently replayed the complete history through that checkpoint. Its RPC data also authenticated the four validators' saved state export against the signed successor at height 5279.

| Checkpoint field | Verified value |
| --- | --- |
| Manifest file SHA-256 | `bd8b65d5994c0beb14235c964efa4acce3b0561f779e9f7fa3a710bc60a59499` |
| Chain ID | `qbtc-hAZu6k-0pCJ8_kYnEedWECmfy76B9ubixqjEDXgFEnE` |
| Execution height | 5278 |
| Block hash | `8cc4a04ffb6ae76c06becdc627a5b7c12a848313af61cf2f08054017bd47c623` |
| AppHash | `ad0a05952c2991b9665a0d26005065f4fae91d8c5419e6104d6cd0781cca1f27` |
| Results hash | `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855` |
| Unspent outputs | 1,029 |
| Total unspent balance | 98.618249999999999998 QBTC |
| Cumulative burned fees | 1.381750000000000002 QBTC |
| Genesis supply | 100.000000000000000000 QBTC |

The observer reached height 8733 in 75.483 seconds from startup. Independent replay through height 5278 took 24.402 seconds. At the subsequent live checkpoint, height 8756, the observer and a validator authenticated the observer's own full snapshot with AppHash `3ff8935a1687f976e980ff39e11075659a55a77dc88bc3922b002a24379e76f5`. Every output and the total burned fees still matched the workload checkpoint.

For a new run, use the private Docker regression fixture and retain the manifest and one verified validator snapshot. Follow the [observer guide](testnet-observer.md#start-and-verify) using a fresh node home and a validator peer from that fixture. Check that the observer reports voting power zero, the expected chain ID, and a synchronized tip at or above the snapshot's successor height. Set `observer_rpc` to the observer endpoint and use the verified candidate binary from the archive root.

```sh
height=$(jq -er '.execution_height | select(. > 0)' validator-snapshot.json)
./qbtc-node verify --manifest testnet-manifest.json --rpc "$observer_rpc" --height "$height"
./qbtc-node verify-snapshot --manifest testnet-manifest.json --rpc "$observer_rpc" --snapshot validator-snapshot.json
```

Compare the replay and snapshot receipts for chain ID, height, block hash, AppHash, results hash, and cumulative burned fees. Use the authenticated snapshot to reconcile unspent outputs and owner balances. Hashes and heights will differ when a new fixture generates its own genesis and validator identities.
