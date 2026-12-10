# QBTC wire v2 candidate readiness

The current signed wire v2 candidate is [`v0.2.0-testnet.5`](#v020-testnet5-rehearsal). It implements 18-decimal amounts, starts from a fresh wire v2 genesis, and includes shared-genesis tooling. Use a dedicated data directory. The compatibility boundary is specified in [Devnet v2](../protocol/devnet-v2.md). The preceding signed candidate, `v0.2.0-testnet.3`, remains documented below.

## Package identity

The table below identifies the earlier `v0.2.0-testnet.3` package. Use the [current package record](#v020-testnet5-rehearsal) for `v0.2.0-testnet.5`.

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
| Package and provenance | Pass | For `v0.2.0-testnet.5`, GitHub-hosted Ubuntu rebuilt both exact archives and signed their digests and build input record. Apple Silicon exercised the matching macOS archive locally. The earlier `v0.2.0-testnet.3` archives passed both hosted native rehearsals and paired provenance. |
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

## v0.2.0-testnet.5 rehearsal

The v0.2.0-testnet.5 archives include the [shared-genesis assembler and operator guide](testnet-shared-genesis.md). The reviewed source was `e4e30fd4034f3cf9ed61ecd11097b4caa1139498`. The [Ledger workflow](https://github.com/qubitcdev-code/QBTC/actions/runs/48324389957) and [hosted Linux package job](https://github.com/qubitcdev-code/QBTC/actions/runs/48324851002/job/148377039932) passed. In the first three [release attempts](https://github.com/qubitcdev-code/QBTC/actions/runs/48324851002/attempts/3), the macOS task timed out before runner assignment and the two-archive provenance job was skipped.

| Target | SHA-256 of the tested archive | Evidence |
| --- | --- | --- |
| Linux amd64 | `f6cf1de47853ebabac2f41a7929a5c4d4234994cd36a5902e9dbc0cd5c7f891d` | The [GitHub Actions archive](https://github.com/qubitcdev-code/QBTC/actions/runs/48324851002/artifacts/16294901975) matched an independent rebuild byte for byte. |
| macOS arm64 | `1aedfc602310ee054ac9ded8807fbe1a2ae1bf3ac50fbd106abfae764c599efb` | The independent rebuild passed the package handoff and transfer checks on Apple Silicon. |

The [provenance recovery run](https://github.com/qubitcdev-code/QBTC/actions/runs/48356625624/attempts/1) rebuilt both archives on GitHub-hosted Ubuntu and verified that they matched the digests above. The [signing job](https://github.com/qubitcdev-code/QBTC/actions/runs/48356625624/job/148493481416) attested both exact archives and the signed build input record. The signing workflow ran from main revision `4e690ae3987756e577c2dcf324a3cefc5a111a2c`. The archive source revision remains `e4e30fd4034f3cf9ed61ecd11097b4caa1139498`.

Download the [two rebuilt archives and checksum files](https://github.com/qubitcdev-code/QBTC/actions/runs/48356625624/artifacts/16311780986) and the [attestation bundle and build inputs](https://github.com/qubitcdev-code/QBTC/actions/runs/48356625624/artifacts/16311900766). The Actions artifacts are scheduled to expire on January 8, 2027 UTC. Follow the [provenance verification guide](testnet-5-provenance.md#verify-the-pair) using the signing workflow revision above. Both hosted archives matched the originally tested files byte for byte. Offline verification authenticated both archives and the build input record against the GitHub-hosted workflow.

Local macOS and Linux validators generated matching shared genesis and peer plans. A fresh observer synced from genesis and independently verified the transfer, finality, and AppHash after quorum recovered. The macOS archive was exercised on a local Apple Silicon host. The GitHub attestation covers the hosted reproducible build and artifact bytes.

In a private Docker regression using the Linux archive above, all 1,018 scheduled transfers finalized with zero missed slots. The four validators restarted one at a time. During each outage the remaining three validators signed a successor that confirmed pending transfers. After recovery, all four validators independently verified the same state at execution height 1362.

| Observation | Result |
| --- | --- |
| Confirmation latency p50 / p95 / p99 | 2.4717 / 3.2896 / 6.6439 seconds |
| Restart to catch-up | 2.257–3.082 seconds |
| Per-validator CPU p95 | 4.24–4.82% of one core |
| Maximum sampled validator RSS | 159.91 MiB |
| Docker JSON log growth across four validators | 11,349,671 bytes |
| AppHash | `c1592cf10c60d61012fc12b24dee2dcb7e54cc5f91b074cec31e5f9605d9647b` |
| Results hash | `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855` |
| Total unspent balance plus cumulative burned fees | 98.618249999999999998 + 1.381750000000000002 = 100 QBTC |

To reproduce the private workload, follow the [Docker regression procedure](devnet-v2-docker.md#run-the-regression) from the reviewed source above. Use the v0.2.0-testnet.5 Linux archive with its checksum sidecar. In a disposable copy of the harness, set the bootstrap's archive version, source revision, and pinned digest to the values in this section. The harness generates fresh keys and a fresh genesis, so heights, hashes, and timings change between runs. Independent operator rehearsal and public activation remain tracked in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).

### Cold recovery of a retained wire v2 chain

A private Apple Silicon rehearsal used the attested `v0.2.0-testnet.5` binary to reopen four offline node homes retained from the signed `v0.2.0-testnet.3` network. The copies reused the same genesis, validator and P2P identities, and latest durable signing state. They advanced past saved signing height 43945 and authenticated the original transfer receipts and a shared state snapshot. After recovery, a new one-atomic-unit transfer with a three-atomic-unit fee finalized at execution height 44478. All four nodes authenticated the same post-transfer balance and fee state.

| Verified or measured item | Local result |
| --- | --- |
| Input verification height reported by the packaged sender | 43973 |
| Invocation of `send` through mempool admission, including full-history replay | 672.674 seconds |
| Saved admission receipt to the reference node's signed-successor commit log | Approximately 2.643 seconds |
| Post-transfer AppHash | `15b936ea21277704f3a95211c8c347b53fc2d0d24ec9177a688598f87a5414fe` |
| Post-transfer burned fees | 1000000000000000005 atomic units |

To reproduce the exercise, stop the disposable wire v2 fixture and retain its matching manifest, current signer state, and node homes. Copy the complete homes into a private rehearsal directory and keep the original signers offline throughout. Start the verified `v0.2.0-testnet.5` binary with distinct loopback listeners and the retained peer identities. Verify a saved snapshot and transfer receipt, confirm block production passes the saved signing heights, and submit a new funded transfer with the [transfer guide](testnet-transfer.md). Authenticate the same post-transfer snapshot from all four endpoints after its signed successor is available. Use the [measurement guide](testnet-deployment-measurements.md#confirmation-and-catch-up) when collecting timing evidence. Heights, hashes, and timings depend on the fixture and host.

This run measured a long local history on one Mac. Independent operator rehearsal and public activation remain deferred under [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).
