# QBTC wire v2 candidate readiness

The signed wire v2 [`v0.2.0-testnet.11` candidate](#v020-testnet11-validation) adds the packaged multi-input transfer workflow. The earlier signed wire v2 [`v0.2.0-testnet.10` candidate](#v020-testnet10-validation) includes corrected archive operator guides and a paired GitHub attestation. The [testnet.8 record](#v020-testnet8-validation) contains the prior local load and fault evidence. The signed wire v2 [`v0.2.0-testnet.7` validation package](#v020-testnet7-validation) adds packaged commit measurements and passed the [sustained Docker rehearsal](#sustained-docker-regression-with-testnet7) and the [local network fault rehearsal](#local-network-partitions-and-recovery-with-testnet7). The earlier [`v0.2.0-testnet.6`](#v020-testnet6-rehearsal) provides the comparison run and its own local fault evidence. Testnet.6 includes the opt-in signed-snapshot sender from [PR #60](https://github.com/qubitcdev-code/QBTC/pull/60). Wire v2 implements 18-decimal amounts and uses its own genesis and dedicated data directory. For compatibility rules, see [Devnet v2](../protocol/devnet-v2.md). Use the record for the archive under test. Earlier signed packages include [`v0.2.0-testnet.5`](#v020-testnet5-rehearsal) and [`v0.2.0-testnet.3`](#package-identity).

## v0.2.0-testnet.11 validation

The signed testnet.11 candidate includes [explicit multi-input wallet transfers](https://github.com/qubitcdev-code/QBTC/pull/113). The packaged node signs each selected input at its transaction position, and the packaged collector verifies the ordered consumed outputs and fee against authenticated receipts from separate endpoints. See the [transfer guide](testnet-transfer.md#spend-multiple-outputs-from-one-wallet). The [case-by-case acceptance report](testnet11-acceptance-report.md) records the wire v2 verdicts and the full signed-archive outage matrix.

| Field | Verified value |
| --- | --- |
| Reviewed main revision | `fdc5c79cfecb406f3e07892f18c1116c02fceb9b` |
| Main Ledger CI | [Run 48548541518](https://github.com/qubitcdev-code/QBTC/actions/runs/48548541518) |
| Package workflow | [Run 48549573318, attempt 1](https://github.com/qubitcdev-code/QBTC/actions/runs/48549573318/attempts/1) |
| Linux native rehearsal | [Hosted Linux job](https://github.com/qubitcdev-code/QBTC/actions/runs/48549573318/job/149162670480) |
| Apple Silicon archive | [Hosted cross-build](https://github.com/qubitcdev-code/QBTC/actions/runs/48549573318/job/149162670817) matched the archive rehearsed locally on Apple Silicon |
| Paired build attestation | [Provenance job](https://github.com/qubitcdev-code/QBTC/actions/runs/48549573318/job/149163900986) |
| Linux amd64 archive SHA-256 | `d23db5f19723c535cfce949e3b576d9efd43b2c1af334367ebadde5ea6c1401e` ([artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48549573318/artifacts/16406882625)) |
| Apple Silicon archive SHA-256 | `68f6ecbd218ccafdd01c752ee8140d800fe17a16aea19f521303cff89aaea619` ([artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48549573318/artifacts/16408287274)) |

Both downloaded archives and their checksum sidecars matched two local builds per target. The paired attestation verified offline against both digests, the exact reviewed source commit, and the exact run attempt. A check using an earlier source commit failed. Reverify retained archives using the [offline procedure](testnet-package.md#verify-retained-archives-offline). The Actions artifacts expire on January 9, 2027 UTC.

The packaged Linux and Apple Silicon rehearsals passed startup and observer replay, commit measurement, abrupt recovery, and validator replacement. Each transfer fixture confirmed a 25 QBTC payment from two inputs and burned one atomic unit. Four validators and a separate observer agreed on the execution commitments. The collector accepted the actual input order and rejected a reversed list.

| Runtime | Height | Transfer hash | AppHash |
| --- | ---: | --- | --- |
| Local Apple Silicon | 16 | `b4e49e4e5bfc958aedf20134fb8e749536bf7cfd4a2a783b8f9dec26c45fca18` | `9cb399cef441c1f7c26f070103f7cbfad5ea198726763d3b186d5e865b13a532` |
| Hosted Linux amd64 | 17 | `af3e3e60c14affadf391d623b61c71bd87ed1d25ac3125fce1237c3607e1d5e3` | `c3367635b06f18b88e672be7edbc2d42e2367f3362814df45415333b464d9a7d` |

Both fixtures reported results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d` and cumulative burned fees of `1000000000000000003` atomic units. Reproduce from the reviewed source revision with the [packaged integration tests](#v020-testnet8-validation) and the extracted testnet.11 binary and collector. Use the [testnet.10 record](#v020-testnet10-validation) for its earlier sustained workload, quorum, mixed-platform, and retained-ledger evidence. [Issue #114](https://github.com/qubitcdev-code/QBTC/issues/114) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)

### Funded recovery with testnet.11

The [local recovery record](testnet11-local-recovery.md) covers a payment during a single outage and two full cold recoveries. In each run a fresh observer replayed both transfers and matched the four validators at a common signed checkpoint.

### Finality and transaction proof rejection

The source-level checks cover FIN-02 and FIN-03 in the [devnet acceptance plan](devnet-acceptance-v0.1.md#4-functional-and-safety-cases). The verifier rejected insufficient votes, invalid slots and flags, altered commit height, round and block ID, and correctly signed headers from another chain or height. It authenticated the exact transaction body and transport hashes when the proof matched committed data. It rejected broadcasts paired with a different proof and valid commits for empty or unrelated blocks.

Run the deterministic checks with the race detector from a checkout containing [Issue #122's regression cases](https://github.com/qubitcdev-code/QBTC/issues/122).

```sh
go test -race -count=1 ./devnet \
  -run '^(TestFullCommitVerification|TestRejectCommitOutsideTrustedContext|TestVerifyTransactionBindsCommittedData)$'
```

The checks exercise the verifier source used in testnet.11. The signed package rehearsals use real reference and observer RPC endpoints to authenticate transfer data and state commitments.

### Local rolling upgrade from testnet.10 to testnet.11

The verified Apple Silicon archives for testnet.10 and testnet.11 ran one disposable four-validator network on loopback. Testnet.10 created the wire v2 ledger and confirmed the initial spend at height 4. Each validator stopped cleanly, retained its original home and current signing state, and restarted with testnet.11. Genesis, P2P key, and validator key digests remained identical. For each offline window, the three remaining validators signed a new transfer block and its successor before the stopped validator restarted.

| Replaced validator | Execution height while offline | Recovered height | Restart through authenticated catch-up |
| --- | ---: | ---: | ---: |
| Validator 1 | 6 | 7 | 1.481 s |
| Validator 2 | 8 | 10 | 1.471 s |
| Validator 3 | 11 | 12 | 1.737 s |
| Validator 4 | 13 | 14 | 1.523 s |

In the second window, one testnet.11 and two testnet.10 validators finalized a 31 QBTC payment funded by 16 pre-upgrade outputs of 2 QBTC each. The signer used descending allocation indexes in the transaction. A 15-input attempt failed for insufficient funds. The confirmed transfer burned three atomic units and returned 0.999999999999999997 QBTC in change. A running testnet.10 validator independently verified the exact same execution. After the upgrade, the bundled testnet.11 collector checked the ordered inputs and fee through a validator and a fresh non-signing observer.

All four upgraded validators and the fresh observer replayed from genesis and authenticated the original height-4 transfer and a common final checkpoint at height 13. The final AppHash was `f656ea7d9385d5ae3b496dccf2b21e142ff43bfb0b637817254e6ff5204735ec` and the results hash was `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The three wallet balances were 0.999999999999999997, 31, and 99.999999999999999996 QBTC. The seven atomic units of cumulative burned fees reconciled the balances to the 132 QBTC genesis supply. All five local processes shut down cleanly.

To reproduce, verify both archives, then create four disposable wire v2 validator homes with testnet.10. Fund one wallet with 16 separately indexed 2 QBTC outputs and a second wallet with 100 QBTC for the initial and subsequent single-input test transfers. Use the [validator restart procedure](testnet-validator.md#start-and-restart) to replace each binary serially. Verify a transaction and its signed successor with three live validators before each restart, and verify that the returning node catches up and reports its original identities. In the second window, use [the multi-input procedure](testnet-transfer.md#spend-multiple-outputs-from-one-wallet). Use the [observer guide](testnet-observer.md#start-and-verify) to replay the final and pre-upgrade checkpoints and the [bundled collector](testnet-transfer.md#record-the-independent-rehearsal-evidence) to authenticate the 16-input transfer. [Issue #116](https://github.com/qubitcdev-code/QBTC/issues/116)

### Multi-input backlog and block input budget

The signed testnet.11 Apple Silicon archive ran four disposable validators on loopback. After stopping two validators, both active nodes held height 4 while their mempools admitted the same 12 disjoint transactions with 16 inputs each. The harness matched the pending transaction hashes from both nodes against every submission receipt.

After one validator returned, three voters signed both transfer blocks and their successors. The first transfer block filled the 128-input wire v2 budget. The next block included the remaining transactions. Independent replay authenticated all 12 original hashes and their ordered inputs. It finished authenticating the complete backlog 9.006 seconds after the restart command on this host.

| Execution height | Transfers | Inputs |
| ---: | ---: | ---: |
| 5 | 8 | 128 |
| 6 | 4 | 64 |

The fourth validator returned, and all four validators and a fresh observer authenticated the height-6 checkpoint and the same 24 unspent outputs. The block hash was `da892fa854b6e770f63cadd5e3c22b385e7a5060e9b74c0252da05025f349743`, AppHash was `844b368d031c438eba0183eae702f0c53768897ef266e3fda9cf69d3849a30c4`, and the results hash was `deb82e155954d6be14592c66ccf7a1ece193eeebcdabaf747b91f44519f09f47`. The sender held 11.999999999999999964 QBTC and the recipient held 372 QBTC. Cumulative burned fees of 36 atomic units reconciled the balances to the 384 QBTC genesis supply. The observer replayed independently from genesis and authenticated each submitted hash at its execution height.

To repeat, fund one disposable wallet with 192 separate 2 QBTC allocations in a fresh four-validator fixture. Stop two validators and wait for a fixed height. Submit 12 [explicit multi-input transfers](testnet-transfer.md#spend-multiple-outputs-from-one-wallet) of 31 QBTC with three atomic units in fees each, using disjoint groups of 16 inputs. Compare pending hashes at both live endpoints. Return one validator and verify the committed transaction inputs, block and successor signatures, and 128-input ceiling. Return the final validator and repeat the same-height state and transfer verification with a [fresh observer](testnet-observer.md#start-and-verify). [Issue #118](https://github.com/qubitcdev-code/QBTC/issues/118)

### Sustained Docker workload with testnet.11

The signed Linux amd64 archive ran four validators on an internal Docker bridge with unpublished ports. The Apple Silicon Mac and Linux VM used for testnet.10 ran the same single-input workload at the same cadence. All 1,018 transfers finalized in 1,801.056 seconds including drain, with 900 steady transfers, 118 burst transfers, and zero missed slots. The harness stopped one validator at a time at minutes 6, 12, 18, and 24. The other three validators signed successors for 8, 8, 6, 8 transfers during the four respective outage windows.

| Observation | testnet.10 | testnet.11 |
| --- | ---: | ---: |
| Confirmation p50 / p95 / p99 | 2.5071 / 2.9620 / 6.2573 s | 2.5133 / 2.9656 / 6.4207 s |
| CPU p95 across validators, percentage of one core | 4.57-5.18% | 4.54-4.97% |
| Peak sampled validator RSS | 146.18 MiB | 148.49 MiB |
| Combined JSON log growth | 11,777,854 bytes | 11,782,834 bytes |
| Restart-to-catch-up range | 2.214-2.622 s | 1.804-2.228 s |

The four validators authenticated byte-identical snapshots at execution height 1,412. AppHash was `cab1b329d51ed470e23c9ed89b7cf30ce3dd2b7350282c8c82c714f50b6150db` and the results hash was `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`. The 1,029 unspent outputs totaled 98.618249999999999998 QBTC. Cumulative fees of 1.381750000000000002 QBTC reconciled the unspent total to 100 QBTC. The workload itself burned 0.381750000000000000 QBTC.

A separate non-signing observer from the signed Apple Silicon archive synced from genesis to height 1,455 in 57.580 seconds over loopback forwards. It independently replayed the workload checkpoint in 18.732 seconds and matched every validator's snapshot receipt, all owner balances, and all 1,018 workload transaction hashes across 887 heights. Both endpoints authenticated its live snapshot at height 1,487 with the same unspent outputs and fee total.

Follow the [Docker workload procedure](devnet-v2-docker.md#run-the-regression) with the testnet.11 archive and recorded digest. Start a [fresh observer](testnet-observer.md#start-and-verify) using the signed Apple Silicon archive, and verify the retained checkpoint by replay and snapshot authentication. Group the confirmed transaction hashes by execution height from `transactions.jsonl`, then compare them with the hashes of the raw transaction bytes at those heights on the observer. Both environments ran on one physical Mac. [Issue #120](https://github.com/qubitcdev-code/QBTC/issues/120) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)


### Mixed-platform shared genesis and recovery with testnet.11

The same attested testnet.11 package pair ran two native Apple Silicon validators and two Linux amd64 validators in an ARM64 Lima guest under Rosetta. The two packaged assemblers produced byte-identical manifests, engine genesis files, peer plans, and handoff records from the same public roster. The local Mac and guest connected through SSH loopback forwards.

| Shared genesis artifact | Verified SHA-256 |
| --- | --- |
| Manifest | `9ede951f92f7d4390321c62869e45c895ce08d59a2de5046627ab6b325ed6c74` |
| Engine genesis | `5c6f0f4c85c78abb1a6d3621d7cc73c9137bd9064f56c037c397428e85946023` |
| Peer plan | `8e704eb5db5884f3023da378cf555a1a68ee5eb227d76edc4fa723e5df67ee38` |

An Apple Silicon client submitted a 25 QBTC transfer through the first Linux validator using 60 and 40 QBTC genesis outputs in index order 1 then 0. The two-input transfer finalized at height 5. The packaged collector used the other Linux validator and a fresh non-signing Apple Silicon observer that had synced from genesis. They authenticated the original transport hash `5ca4c2019d5c93509eaa20451efb50e6b9c17348c6a91a40950862fb4ffc77b1`, the two inputs in their submitted order, 74 QBTC in change, and a 1 QBTC fee burn. The authenticated AppHash was `3036f6dc507c2d13e4a0e8929e01a66ebd5e56648915b307eae298c8f750dad6`.

| Fault | Verified outcome |
| --- | --- |
| One Apple Silicon validator offline | A fresh transfer finalized at height 11. The same validator caught up and authenticated that transfer 1.725 s after restart. |
| One Linux validator offline | A fresh transfer finalized at height 14. The same validator caught up and authenticated that transfer 1.843 s after restart. |
| Both Linux validators offline | The Apple Silicon validators held heights 16 and 16 across 118 observations over 60.018 s. The queued transfer remained unconfirmed. |
| Mixed quorum restored | One Linux validator returned. The three active validators signed the block that finalized the original one-atomic-unit transfer at height 18. |

After the last validator returned, all four validators and the observer authenticated the same height-18 block `0375fbc225785a4c62898a80e9a9f88186022b6b106d40a11888b2667e507249`, AppHash `6b65c345faf39800fcf1d486c7d2ecd48022e32f8fefacd989609927fcfb1e0a`, and results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender retained 73999999999999999987 atomic units and the recipient retained 25000000000000000003. The 1000000000000000010 atomic units burned reconciled the five UTXOs to the 100 QBTC genesis supply. The local evidence checker rejected a changed Linux AppHash and reversed input order in copies of the receipts. All five QBTC processes shut down cleanly and the guest returned to its stopped state.

To repeat, verify the [testnet.11 archive pair](#v020-testnet11-validation) and use the [mixed-platform reproduction steps](#mixed-platform-shared-genesis-with-testnet7). Fund a disposable wallet with 40 and 60 QBTC allocations. Submit with [explicit input order](testnet-transfer.md#spend-multiple-outputs-from-one-wallet) through one Linux validator and authenticate the transfer with the other Linux endpoint and a fresh observer. The Mac and guest ran on one physical host. [Issue #128](https://github.com/qubitcdev-code/QBTC/issues/128) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)

## v0.2.0-testnet.10 validation

The signed testnet.10 packages include the corrected archive operator guides from [PR #96](https://github.com/qubitcdev-code/QBTC/pull/96). The [standard package workflow](testnet-package.md#sign-a-locally-rehearsed-apple-silicon-archive) used the local Apple Silicon rehearsal mode from [PR #99](https://github.com/qubitcdev-code/QBTC/pull/99). The hosted macOS jobs for both [testnet.9 attempts](https://github.com/qubitcdev-code/QBTC/actions/runs/48511444241) ended before runner assignment and the paired attestation was skipped. The ledger and node source are unchanged since testnet.8.

| Field | Verified value |
| --- | --- |
| Reviewed main revision | `3ff38ed38a6bb5539adb5e25ff1394daa69a92ec` |
| Main Ledger CI | [Main-branch run 48517005156](https://github.com/qubitcdev-code/QBTC/actions/runs/48517005156) |
| Package workflow | [Exact run attempt](https://github.com/qubitcdev-code/QBTC/actions/runs/48517908607/attempts/1) |
| Linux native rehearsal | [Hosted Linux job](https://github.com/qubitcdev-code/QBTC/actions/runs/48517908607/job/149052710445) |
| Apple Silicon archive | [Hosted Linux cross-build](https://github.com/qubitcdev-code/QBTC/actions/runs/48517908607/job/149052709783) with matching local Apple Silicon rehearsal |
| Paired build attestation | [Provenance job](https://github.com/qubitcdev-code/QBTC/actions/runs/48517908607/job/149053652516) |
| Apple Silicon archive SHA-256 | `6b7a6aa304a6a6797b3b0583e41d4cbc1e481477ab12c0073057bc4a1528a07b` ([artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48517908607/artifacts/16390971912)) |
| Linux amd64 archive SHA-256 | `0e4d4199c17a937357abb3e99ee7e4f5ed322043131faf5e3ee29bff64323bd4` ([artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48517908607/artifacts/16390583117)) |

The downloaded archives and sidecars matched independent local rebuilds byte for byte. The hosted cross-build matched the digest of the Apple Silicon archive that passed the four native integration tests. [Offline verification](testnet-package.md#verify-retained-archives-offline) authenticated both archives against the same signed statement, exact run attempt, and full source revision. A different source revision was rejected. The Actions artifacts expire on 2027-01-09 UTC.

A clean local Apple Silicon extraction followed the bundled startup and transfer guides on four loopback validators and a separate observer. The observer synced from genesis and independently authenticated the transfer at its execution height using the signed successor. Both paths agreed on the following record.

| Checkpoint | Verified value |
| --- | --- |
| Execution height | 3 |
| Transaction hash | `6df0040902636f6b041a10b8983075e97a9b04b3db8f91910447d4d10525cd8d` |
| AppHash | `7d6ac85d6f7194eb6e770617c03c4cad69da44a09b2eb893f05c50398295aac8` |
| Results hash | `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d` |
| Funds | 100 QBTC at genesis, 10 QBTC to the recipient, 89 QBTC change, and a single 1 QBTC fee burn |

Reproduce the tests with the [exact-package commands](#v020-testnet8-validation) and the [bundled test transfer procedure](testnet-transfer.md). The separate deployment and independent-operator gates remain pending in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24). Candidate validation is tracked in [Issue #100](https://github.com/qubitcdev-code/QBTC/issues/100).

### Sustained Docker workload and native observer replay

The signed Linux amd64 archive ran four validators on an internal Docker bridge with unpublished ports. The same Apple Silicon Mac and Linux VM used for testnet.8 ran the same workload. All 1,018 transfers finalized in 1,801.172 seconds including drain, with 900 steady transfers, 118 burst transfers, and zero missed slots. The harness stopped one validator at a time at minutes 6, 12, 18, and 24. The other three validators signed successors for 7, 8, 6, 8 transfers during the four respective outage windows.

| Observation | testnet.8 | testnet.10 |
| --- | ---: | ---: |
| Confirmation p50 / p95 / p99 | 2.5080 / 2.9619 / 6.2702 s | 2.5071 / 2.9620 / 6.2573 s |
| CPU p95 across validators, percentage of one core | 4.57-5.16% | 4.57-5.18% |
| Peak sampled validator RSS | 145.84 MiB | 146.18 MiB |
| Combined JSON log growth | 11,794,239 bytes | 11,777,854 bytes |
| Restart-to-catch-up range | 2.224-2.247 s | 2.214-2.622 s |

The four validators authenticated byte-identical snapshots at execution height 1,413. AppHash was `c2acc41478932a136b04db0c7b95437cce5459dae180a7a077b03c5a4dd4ee74` and the results hash was `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`. The 1,029 unspent outputs totaled 98.618249999999999998 QBTC. Cumulative fees of 1.381750000000000002 QBTC reconciled the unspent total to 100 QBTC. The workload itself burned 0.381750000000000000 QBTC.

A separate non-signing observer from the signed Apple Silicon archive synced from genesis to height 1,454 in 54.264 seconds over loopback forwards. It independently replayed the workload checkpoint in 17.910 seconds and matched every validator's snapshot receipt, all owner balances, and all 1,018 workload transaction hashes across 888 heights. Both endpoints authenticated its live snapshot at height 1,487 with the same unspent outputs and fee total.

Follow the [Docker workload procedure](devnet-v2-docker.md#run-the-regression) with the testnet.10 archive and recorded digest. Start a [fresh observer](testnet-observer.md#start-and-verify) using the signed Apple Silicon archive, and verify the retained checkpoint by replay and snapshot authentication. Group the confirmed transaction hashes by execution height from `transactions.jsonl`, then compare them with the hashes of the raw transaction bytes at those heights on the observer. Both environments ran on one physical Mac. [Issue #102](https://github.com/qubitcdev-code/QBTC/issues/102) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)


### Quorum recovery and P2P partitions with testnet.10

The exact signed Apple Silicon archive passed the [loopback P2P partition rehearsal](devnet-quorum-matrix.md#p2p-partitions) with the same four processes and signer identities throughout. In the 3:1 partition the three connected validators signed a new transfer at height 13 while the isolated validator stayed at height 7. The recovered validator authenticated the same transfer and execution after healing.

In the 2:2 partition, all four validators stayed at height 18 for 60.080 seconds across 74 observations after the 10-second drain. The fresh one-atomic-unit transfer remained unconfirmed throughout the split. After restoring the links, that exact transfer finalized at height 19. The four-way audit completed 9.374 seconds after healing. AppHash was `042f4c552cb697ff89758a91e57d4e96c0be46bda1a197993c3acca70d108c4c` and the results hash was `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender had 98996999999999999999 atomic units and the recipient had 1000000000000000001 atomic units. The balances and the 3000000000000000 atomic units burned in fees reconciled to the 100 QBTC genesis supply.

The same packaged binary passed all ten cases in the [four-validator quorum matrix](devnet-quorum-matrix.md#run). Each individual outage confirmed a fresh transfer with three active validators. Across the six pairs, both survivors held their authenticated heights for 60.020 to 60.027 seconds after draining prior votes. Restoring a third validator confirmed the original queued spend and a new fee-bearing spend. Restoring the fourth produced the same authenticated block, AppHash, results hash, UTXO set, and fee accounting at each case's final checkpoint. Fourth-validator catch-up and authentication took 1.885 to 3.340 seconds across the ten cases.

| Case | Authenticated stall | Final execution height | Fourth validator recovery and verification |
| --- | ---: | ---: | ---: |
| `offline-1` | n/a | 8 | 3.340 s |
| `offline-2` | n/a | 8 | 2.600 s |
| `offline-3` | n/a | 8 | 3.071 s |
| `offline-4` | n/a | 8 | 1.885 s |
| `pair-1-2` | 60.027 s | 10 | 2.990 s |
| `pair-1-3` | 60.025 s | 11 | 2.731 s |
| `pair-1-4` | 60.020 s | 10 | 2.082 s |
| `pair-2-3` | 60.022 s | 10 | 2.576 s |
| `pair-2-4` | 60.022 s | 11 | 2.564 s |
| `pair-3-4` | 60.022 s | 11 | 2.260 s |

Run the documented commands from the harness checkout with the verified archive and digest above. Set `QBTC_TEST_NODE_BINARY` to the extracted Apple Silicon binary for the full matrix. Both rehearsals used separate disposable loopback fixtures on one Mac. [Issue #104](https://github.com/qubitcdev-code/QBTC/issues/104) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)

### Mixed-platform shared genesis and quorum recovery

The exact signed pair ran two native Apple Silicon validators and two Linux amd64 validators in an ARM64 Lima guest with Rosetta. Both packaged assemblers took the same public roster and produced byte-identical manifests, engine genesis, peer plans, and handoff records. Every node listener used loopback. The fresh non-signing Apple Silicon observer verified the initial 25 QBTC transfer at height 5. The packaged collector matched its receipt against a Linux reference validator.

| Observation | Verified result |
| --- | --- |
| One Mac validator offline | Three voters confirmed a fresh transfer at height 11. The returning Mac validator caught up and authenticated the transfer in 2.028 seconds. |
| One Linux validator offline | Three voters confirmed a fresh transfer at height 14. The returning Linux validator caught up and authenticated the transfer in 1.952 seconds. |
| Both Linux validators offline | The Mac nodes held heights 15 and 15 across 118 observations over 60.512 seconds. The queued transfer remained unconfirmed. |
| Mixed quorum restored | One Linux validator returned and three voters confirmed the original queued one-atomic-unit transfer at height 16. All four validators and the observer authenticated that same execution and accounting. |

The final AppHash was `11e018c84cf18c29f0c8a501173c9b309534104570e20e825c108e94cabece4b` and the results hash was `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender held 73999999999999999987 atomic units and the recipient held 25000000000000000003 atomic units. Together with 1000000000000000010 atomic units of cumulative burned fees, they reconciled to the 100 QBTC genesis supply.

Use the [verified testnet.10 package pair](#v020-testnet10-validation) and the [mixed-platform reproduction procedure](#mixed-platform-shared-genesis-with-testnet7). Both runtimes shared one physical Mac. [Issue #106](https://github.com/qubitcdev-code/QBTC/issues/106) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)

### Reopening a retained wire v2 ledger with testnet.10

The signed Apple Silicon testnet.10 executable reopened four offline copies of the retained wire v2 fixture last run with signed testnet.6. The copies kept the complete histories, validator and P2P identities, engine genesis, and durable signing state. The original signer-state, genesis, and UTXO database digests matched before and after the rehearsal. All listeners bound to loopback on one Mac.

All four endpoints authenticated the saved execution checkpoint at height 43,949 and advanced beyond saved signing height 43,950. The restored UTXOs and cumulative fee total matched the saved state. A fresh one-atomic-unit transfer used the authenticated snapshot and burned a three-atomic-unit fee. All four nodes authenticated the new state at height 43,954. A separate verifier process used the running reference node to replay the entire history from genesis and authenticated the exact submitted transaction and the same block, AppHash, and results hash.

| Observation | Verified result |
| --- | --- |
| Four-validator restart through the saved signing height | 3.443 seconds |
| Snapshot-funded send through mempool admission | 0.024 seconds |
| Full-history replay with exact transfer verification | 582.651 seconds |
| New AppHash | `f9c7d580bec6e9bde8157d18fef25da59d7b3a7d5ab7874396b3eaa5897cd7fe` |
| Results hash | `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d` |
| Cumulative burned fees | 1000000000000000008 atomic units |

To reproduce the test, use the [retained-chain recovery procedure](#cold-recovery-of-a-retained-wire-v2-chain) with the verified testnet.10 Apple Silicon archive and a disposable wire v2 fixture that has been stopped. Check the saved manifest and an authenticated snapshot before sending a new transaction. Use the [snapshot send procedure](testnet-transfer.md#use-an-authenticated-snapshot-on-a-long-testnet-history), then verify the new transaction by replay with `qbtc-node verify --tx-hash`. Keep the original signers offline throughout the rehearsal. [Issue #108](https://github.com/qubitcdev-code/QBTC/issues/108) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)

### Rejecting retained wire v1 data with testnet.10

The signed Apple Silicon testnet.10 executable rejected four incompatible variants of a stopped wire v1 validator home. That home came from a four-validator loopback network started with [signed wire v1 testnet.2](https://github.com/qubitcdev-code/QBTC/actions/runs/48011782419/attempts/1), built from `bc5402ca508064b11baa6020dff7ad06b5d8cdda`, with archive SHA-256 `bf9758cf9f1df82bc720a7a2fff4702d9e0adbc7b3bf00dfe9b252e90b5b7e53`.

| Disposable node home | Startup rejection | Files with unchanged SHA-256 |
| --- | --- | ---: |
| Wire v1 genesis and stores | Genesis requires protocol version 2 | 27 |
| Wire v2 genesis and wire v1 stores | Stored consensus genesis has a different network or application version | 27 |
| Wire v2 genesis and retained wire v1 blocks with the consensus state removed | Stored block data has no initialized consensus state | 22 |
| Wire v2 genesis and only the wire v1 application database retained from the consensus and application stores | Unsupported ledger schema 1 | 17 |

The original wire v1 homes remained unchanged during the rejection tests. After restarting under the original executable, all four validators reached height 7 and authenticated the existing height-5 transfer with AppHash `93dc00f0606c96f5cbd6f59919c3d96b1fa3a7e906f6af0857f0282c3251fba0` and results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender and recipient balances were 74 and 25 QBTC with a single 1 QBTC fee burn.

To repeat the check, verify both packages, start a disposable four-validator wire v1 fixture, confirm a fee-bearing transfer, and stop all four nodes. Create four offline copies of one home and prepare the genesis and store combinations in the table. Use a valid wire v2 genesis and distinct loopback listeners. Hash every file in each copy before and after attempting startup with testnet.10. Require the listed diagnostic, a nonzero process exit, and identical digests. Reopen only the original homes with the wire v1 binary and authenticate the original transfer again. Use a fresh genesis and separate node homes for wire v2. [Wire v2 transition rules](../protocol/devnet-v2.md#local-transition-and-verification) · [Issue #110](https://github.com/qubitcdev-code/QBTC/issues/110)

## Package identity

The table below identifies the earlier `v0.2.0-testnet.3` package.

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

Use the [independent rehearsal record](testnet-operator-record.md) to capture the operator inputs, authenticated transfer, and deployment measurements before review.

| Gate | Status | Evidence or required input |
| --- | --- | --- |
| Package and provenance | Pass | The [testnet.11 archives](#v020-testnet11-validation) passed paired provenance, native Linux rehearsal, and matching local Apple Silicon rehearsal. The [testnet.10 archives](#v020-testnet10-validation) passed paired provenance, Apple Silicon local rehearsal, and native Linux rehearsal. For `v0.2.0-testnet.8`, `v0.2.0-testnet.7`, and `v0.2.0-testnet.6`, both native package jobs and the paired GitHub attestation passed. Offline verification tied each archive pair to its reviewed main commit. For `v0.2.0-testnet.5`, GitHub-hosted Ubuntu rebuilt both exact archives and signed their digests and build input record. Apple Silicon exercised the matching macOS archive locally. The earlier `v0.2.0-testnet.3` archives passed both hosted native rehearsals and paired provenance. |
| Wire v2 amounts and compatibility | Pass for the candidate | Use the [precision acceptance procedure](devnet-v2-precision.md) and the [wire v2 specification](../protocol/devnet-v2.md). The native package exercise includes a 25 QBTC transfer and a one-atomic-unit transfer, with exact fees and balances. The [testnet.10 wire v1 rejection rehearsal](#rejecting-retained-wire-v1-data-with-testnet10) preserved all files in four incompatible node homes. |
| Local startup, availability, and recovery | Pass | The [testnet.11 rolling upgrade](#local-rolling-upgrade-from-testnet10-to-testnet11) preserved signing state and confirmed a transfer during each of four upgrade windows. The [testnet.11 input budget rehearsal](#multi-input-backlog-and-block-input-budget) finalized a 192-input backlog across two blocks after restoring quorum. The [testnet.11 mixed-platform rehearsal](#mixed-platform-shared-genesis-and-recovery-with-testnet11) verified byte-identical shared genesis, an ordered two-input transfer, recovery, and matching receipts across both signed targets. The [testnet.11 Docker rehearsal](#sustained-docker-workload-with-testnet11) repeated the testnet.10 workload and confirmed all 1,018 transfers through four sequential restarts. The [testnet.10 Docker rehearsal](#sustained-docker-workload-and-native-observer-replay) confirmed all 1,018 transfers through four sequential restarts. The [testnet.10 quorum and partition rehearsal](#quorum-recovery-and-p2p-partitions-with-testnet10) passed all ten validator outage combinations and both loopback partitions. The [testnet.10 mixed-platform rehearsal](#mixed-platform-shared-genesis-and-quorum-recovery) confirmed shared genesis and recovery with both signed targets. The signed testnet.6, testnet.7, and testnet.8 packages passed fresh startup, recovery, and separate 30-minute four-validator Docker regressions. The [testnet.10 retained-chain rehearsal](#reopening-a-retained-wire-v2-ledger-with-testnet10) reopened the earlier testnet.6 fixture and verified a post-upgrade transfer by replaying from genesis. The [testnet.8 mixed-platform rehearsal](#mixed-platform-shared-genesis-with-testnet8) confirms shared genesis and recovery across both signed targets. For the Docker procedure and the 30-minute run, see [PR #41](https://github.com/qubitcdev-code/QBTC/pull/41). The [testnet.8 fault rehearsal](#quorum-recovery-and-p2p-partitions-with-testnet8) covers all ten validator outages and both network partitions. The [testnet.7 fault rehearsal](#local-network-partitions-and-recovery-with-testnet7) includes the instrumented source crash cases. The [abrupt restart rehearsal](#local-abrupt-restart-with-testnet6) records the earlier testnet.6 crash results. |
| Local observer sync, finality, and state | Pass | The [testnet.11 recovery checks](testnet11-local-recovery.md) matched observer replay to four signed snapshot receipts after recovery. The [testnet.10 native observer](#sustained-docker-workload-and-native-observer-replay) replayed the signed checkpoint from genesis and matched all workload transaction hashes. Fresh non-signing observers independently replayed the testnet.6, testnet.7, and testnet.8 Docker workload checkpoints from genesis. The testnet.7 and testnet.8 observers also verified all 1,018 workload transfers in each fixture at their recorded heights. |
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

## v0.2.0-testnet.6 rehearsal

The reviewed main revision is `912e1c8f89712bf76d86d2540603aebf8f75e356`. The [main Ledger run](https://github.com/qubitcdev-code/QBTC/actions/runs/48464968552) passed. The [candidate workflow](https://github.com/qubitcdev-code/QBTC/actions/runs/48465219600/attempts/1) passed both native package rehearsals and the [paired provenance job](https://github.com/qubitcdev-code/QBTC/actions/runs/48465219600/job/148876080071).

| Target | Attested archive SHA-256 | Hosted evidence |
| --- | --- | --- |
| Linux amd64 | `d5670961dcebe96553a583b60e582ba06eb931e22a9178ebdb1e90c298c6d5f0` | [Native rehearsal](https://github.com/qubitcdev-code/QBTC/actions/runs/48465219600/job/148875394625) and [archive](https://github.com/qubitcdev-code/QBTC/actions/runs/48465219600/artifacts/16364095070) |
| macOS arm64 | `8105bb6f8b15ccc940d1d282c107e965c6c437845267fe061e74fe47d71d1997` | [Native rehearsal](https://github.com/qubitcdev-code/QBTC/actions/runs/48465219600/job/148875393317) and [archive](https://github.com/qubitcdev-code/QBTC/actions/runs/48465219600/artifacts/16363376888) |

Follow the [standard package verification procedure](testnet-package.md#candidates-built-by-the-standard-package-workflow) with version `v0.2.0-testnet.6`, run ID `48465219600`, and the exact revision above. Both archives matched local rebuilds byte for byte. The two SHA-256 digests were verified offline against one GitHub attestation using repository `qubitcdev-code/QBTC`, workflow `.github/workflows/testnet-package.yml`, ref `refs/heads/main`, the exact source revision, and workflow attempt 1. Each archive contains a matching `BUILD-INFO.json`. If Actions artifacts have expired, obtain the archives, sidecars, and attestation bundle from a maintainer. For offline verification, supply `--bundle candidate.attestations.jsonl` and `--custom-trusted-root trusted-root.jsonl` to the same attestation command. Obtain the root independently with `gh attestation trusted-root` from a trusted online environment.

The exact Apple Silicon archive passed a fresh four-validator and observer run from genesis. It exercised a default replay-funded 25 QBTC transfer, a one-atomic-unit snapshot-funded transfer with one validator offline, and recovery of the fourth validator. The observer replayed the confirmed transfers and authenticated their AppHash, results hash, balances, and fees. The packaged transfer code and observer queries used wire v2 amounts.

### Retained-chain snapshot-funded transfer

A separate Apple Silicon run restored four copies of the retained wire v2 test fixture from saved signing height 43945. The original homes remained offline and their signing-state digests matched before and after the test. The package authenticated a recent complete snapshot and submitted a one-atomic-unit transfer with a three-atomic-unit fee.

| Verified or measured item | Local result |
| --- | --- |
| Authenticated input height | 43947 |
| Send invocation through mempool admission with the snapshot already available | 0.023 seconds |
| Confirmed transfer execution and reconciled state height | 43949 |
| AppHash | `c7599287095409d95d8e6e7de70479ceb1a86e44daf12c923aa344992c9df5ff` |
| Results hash | `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d` |
| Cumulative burned fees | 1000000000000000005 atomic units |

All four endpoint proofs agreed, including the output state and fee total. To reproduce the transfer on an isolated fixture, follow the [operator snapshot procedure](testnet-transfer.md#use-an-authenticated-snapshot-on-a-long-testnet-history). Record admission and signed-successor observation separately. The snapshot path relies on the fixed validator commitment for prior execution. The default sender and the observer replay procedure independently execute history from genesis.

External operator rehearsal and public activation remain deferred in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).

### Sustained Docker regression with testnet.6

The signed Linux amd64 testnet.6 package ran four fresh validators on an internal Docker bridge on one Apple Silicon Mac. The 30-minute schedule confirmed 1,018 transfers in 1800.851 seconds including drain, with zero missed slots. All validator ports remained unpublished. The workload took the validators offline one at a time at minutes 6, 12, 18, and 24. The signed successors produced by the other three validators confirmed 6, 7, 7, 8 transfers in those windows, respectively. Return to the live height recorded at restart took 1.805 to 2.209 seconds across the four restarts.

| Observation | v0.2.0-testnet.5 | v0.2.0-testnet.6 |
| --- | --- | --- |
| Linux guest | Alpine with Docker Engine 29.9.3 | Ubuntu 26.04.1 with Docker Engine 29.10.1 |
| Confirmation p50 / p95 / p99, seconds | 2.4717 / 3.2896 / 6.6439 | 2.5130 / 2.9662 / 6.6846 |
| Per-validator CPU p95, percent of one core | 4.24 to 4.82 | 4.72 to 5.17 |
| Maximum sampled validator RSS, MiB | 159.91 | 146.02 |
| Total Docker JSON log growth, bytes | 11,349,671 | 11,779,122 |

Both runs used Rosetta and the same load schedule. These observations reflect different local guest environments. The latency covers the beginning of broadcast through local observation of the signed successor, including RPC and polling.

All four testnet.6 instances authenticated identical snapshots at execution height 1412. The AppHash was `0c73c59c714a8b38c158f1bab8689cba69eedce7269f12269747116a55472b40` and the results hash was `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`. The 1,029 UTXOs totaled 98.618249999999999998 QBTC. Cumulative burned fees were 1.381750000000000002 QBTC, including 0.381750000000000000 QBTC during the workload. The audited unspent balance and burned fees totaled 100 QBTC.

After the timed load, a fresh native Apple Silicon observer using the signed testnet.6 macOS archive synced from genesis to height 1454 in 56.633 seconds. The observer had voting power zero. Its independent execution through the audit height took 18.038 seconds. It authenticated the same AppHash, results hash, and fee state, and matched all 1,018 transport hashes at their recorded heights.

To reproduce the local run, follow the [Docker workload procedure](devnet-v2-docker.md#run-the-regression). Pass the archive SHA-256 above to both harness commands with `--archive-sha256`. Start a fresh [observer](testnet-observer.md#start-and-verify) against the fixture, then verify the retained checkpoint at the recorded test height using both genesis replay and snapshot authentication. Use loopback tunnels for the local observer RPC and peer connection when crossing the guest boundary. Record the manifest digest, timing, four receipts, and accounting before stopping the fixture.

### Signed candidate quorum recovery

The [full-duration validator matrix](devnet-quorum-matrix.md#run) passed all ten scenarios with the signed testnet.6 Apple Silicon binary selected through `QBTC_TEST_NODE_BINARY`. The matrix used the archive and source revision above. It initialized and restarted the same candidate binary through its normal command line on one Mac, using a fresh isolated four-validator network for every case.

| Case | Survivor height observation, seconds | First confirmed and anchored transfer, seconds | Agreed final execution height | Final validator catch-up and verification, seconds |
| --- | ---: | ---: | ---: | ---: |
| `offline-1` | Single outage | 6.821 | 8 | 3.034 |
| `offline-2` | Single outage | 6.847 | 8 | 2.866 |
| `offline-3` | Single outage | 2.586 | 8 | 2.313 |
| `offline-4` | Single outage | 6.751 | 8 | 1.806 |
| `pair-1-2` | 60.019 | 10.151 | 11 | 3.147 |
| `pair-1-3` | 60.017 | 9.290 | 11 | 2.706 |
| `pair-1-4` | 60.021 | 7.448 | 10 | 2.138 |
| `pair-2-3` | 60.026 | 5.424 | 10 | 2.506 |
| `pair-2-4` | 60.017 | 4.714 | 11 | 2.584 |
| `pair-3-4` | 60.024 | 4.980 | 11 | 2.232 |

All six two-validator pairs held both surviving endpoints at their authenticated heights during the 60-second observation after a 10-second drain. The fresh transfer entered a survivor's mempool during the stall. Restoring the third validator with its existing signer and ledger files finalized that exact queued transfer at zero fee, then finalized a fresh fee-bearing transfer. Restoring the fourth produced agreeing block hashes, AppHash, results commitments, UTXOs, and burned fees across all four local validators. For single outages, the first-transfer interval starts after shutdown. For pair outages, it starts before restarting the third validator. The intervals include observing the signed successor.

The source integration fixture also passed its single-outage and quorum-loss smoke cases with the override unset. Keep the JSON event log with the archive identity, per-case transport hashes, and authenticated state commitments. See [Issue #65](https://github.com/qubitcdev-code/QBTC/issues/65).

### Local P2P partitions with testnet.6

The [local partition rehearsal](devnet-quorum-matrix.md#p2p-partitions) exercised the signed Apple Silicon testnet.6 package. It held the four loopback validator processes and their signer identities constant and changed only the TCP relays between the peers.

- In the 3:1 partition, exactly the three connected validators signed the fresh transfer at height 13. The isolated validator held height 7. After reconnecting, all four authenticated the same transfer, UTXO state, and results.
- In the 2:2 partition, each group held its recorded heights after a 10-second drain. The four recorded heights were 17, 17, 17, 17. The minimum-unit transfer entered a mempool and remained unconfirmed throughout 60.248 seconds across 74 observations.
- After healing the 2:2 partition, the queued transfer finalized at execution height 18. All four endpoints completed the same-height verification in 7.754 seconds from healing. The AppHash was `50eb175be0173402eedd7b373df7b87ae98791fbf8d9658e096159799dd7f68a` and the results hash was `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender and recipient held 98996999999999999999 and 1000000000000000001 atomic units, respectively. Their balances plus the 3000000000000000 atomic units burned reconciled to the 100 QBTC genesis supply.

Both tests ran in one physical failure domain on the local Mac. [Issue #67](https://github.com/qubitcdev-code/QBTC/issues/67) records the scope. [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24) tracks independent deployment and public activation.

### Local abrupt restart with testnet.6

The signed Apple Silicon archive (SHA-256 `8105bb6f8b15ccc940d1d282c107e965c6c437845267fe061e74fe47d71d1997`) passed two independent runs on one Mac with four freshly provisioned loopback validators of equal voting power. In both runs, a 10 QBTC transfer finalized at execution height 5, and all four validators verified the signed state at that height before receiving SIGKILL. After restarting from their existing homes and replaying height 5, all four agreed on the original block and signed successor's AppHash and results hash. They reported the expected two UTXOs and one 1 QBTC fee burn. Each validator rejected the already-confirmed transfer. A new spend of the recovered change finalized at height 8, and each validator contributed a verified vote at height 8 or later.

| Run | Transfer at height 5 AppHash | Recovered change spend at height 8 AppHash |
| --- | --- | --- |
| 1 | `e52a9cd19620a69f63781c7c9626ff5d056bfb3a12e4709f2a8647b7e65c08cd` | `f7b51ba5e50bd0268b5d6cd6208bb1122936d72633bdce52dee32e54124d9033` |
| 2 | `0e7ce5037c3307001cc3ba2884aa648fc3573fae5fa2e2db665863701b3aa2d6` | `7ded3433082890cd3e5a3e33b2372f757a64be0cc5f24d1b26021dcd3249a24a` |

Both runs agreed across all four endpoints at both heights. The result was one successful transaction at each height, with the canonical results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender, recipient, and cumulative burned fees were 89, 10, and 1 QBTC at height 5 and 88, 10, and 2 QBTC at height 8. Both checkpoints reconciled to the 100 QBTC genesis supply. Fresh validator identities give each run a different genesis and AppHash. See [Issue #69](https://github.com/qubitcdev-code/QBTC/issues/69).

To reproduce from the repository with the exact verified binary, unpack the archive following the [package guide](testnet-package.md#verify-and-extract-a-candidate) and run:

```sh
QBTC_TEST_NODE_BINARY=/absolute/path/to/qbtc-node \
  go test -race -tags=devnet_integration -run '^TestPackagedHardKillRecovery$' -count=2 -timeout=4m -v ./devnet
```

The package workflow runs the same recovery test against the archive it builds on each target. Separately, the instrumented tests at signed source revision `912e1c8f89712bf76d86d2540603aebf8f75e356` passed four injected commit interruptions and the height-zero genesis interruption on Apple Silicon. These interruptions followed block decision, ABCI finalization, durable ledger commit, and the point just before the CometBFT state write. Each commit case authenticated the recovered AppHash and results hash at the original execution height, preserved one spend and fee burn, and rejected duplicate or conflicting spends. Use the following command from that source revision:

```sh
go test -race -tags=devnet_integration \
  -run '^(TestCommitCrashRecovery|TestGenesisCrashRecovery)$' -count=1 -timeout=6m -v ./devnet
```

## v0.2.0-testnet.7 validation

The standard package workflow built both signed archives from main revision `d56d5244ae21433541e9779d6576d994f7957edc`. [PR #72](https://github.com/qubitcdev-code/QBTC/pull/72) adds `qbtc-node commit-metrics` and updates the bundled [deployment measurement guide](testnet-deployment-measurements.md). The testnet.6 results above cover its own archive and provide the workload comparison and local quorum and partition evidence.

| Field | Verified value |
| --- | --- |
| Main Ledger run | [48478588565](https://github.com/qubitcdev-code/QBTC/actions/runs/48478588565) |
| Native package rehearsals | [48478694449, attempt 1](https://github.com/qubitcdev-code/QBTC/actions/runs/48478694449/attempts/1) |
| Paired build attestation | [Job 148921451028](https://github.com/qubitcdev-code/QBTC/actions/runs/48478694449/job/148921451028) |
| Apple Silicon archive SHA-256 | `2aea683fe0a4d5f5b48dca9776ce33fd444a6bb3fce2410186b6dfab8322035c` ([artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48478694449/artifacts/16369326976)) |
| Linux amd64 archive SHA-256 | `d98750692083e9c4c33ca55dc151141844144a49a9c23379aa97b9f20eefb99c` ([artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48478694449/artifacts/16369147094)) |

Independent builds on the local Mac matched both downloaded archives and checksum sidecars byte for byte. Offline attestation verification checked the repository identity, main ref, source revision, GitHub-hosted signer workflow, and run attempt. It required both measured archive digests as subjects of the same signed statement. Follow the [standard package procedure](testnet-package.md#candidates-built-by-the-standard-package-workflow) with the archive identities above. The Actions artifacts expire on January 9, 2027 UTC. Retain both archives, both checksum sidecars, and the paired attestation bundle for [offline verification](testnet-package.md#verify-retained-archives-offline).

Both hosted jobs used the built archive to authenticate a captured commit, confirm a transfer from genesis through a separate observer, and recover all four validators after SIGKILL. The exact signed Apple Silicon archive passed the same three tests in separate disposable four-validator fixtures on one Mac.

- The measurement fixture authenticated a commit with four block votes at height 3 and measured 13,488 serialized protobuf bytes. A request with the wrong height produced no report.
- The transfer fixture finalized 25 QBTC at execution height 5. A one-atomic-unit transfer finalized at height 12 with three validators online. After recovery the four validators and observer agreed on AppHash `72eb865ed55e7d6fc68a61ef429885ed6d9f1777f9411b20ac9047f6f0ebf14e` and results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender and recipient balances were 73999999999999999997 and 25000000000000000001 atomic units, with 1000000000000000002 atomic units burned in fees.
- The abrupt restart fixture retained its original transfer at height 5 across all four SIGKILL exits. Every validator rejected the repeated transaction. A fresh change spend finalized at height 8 with AppHash `beaa062661ea36280050bae904b2187b84a402ea21530ce47f5710ca5c60de24` and 2 QBTC in cumulative burned fees.

Reproduce the three checks from the exact reviewed source revision with `package_dir` set to the absolute path of the verified extraction:

```sh
QBTC_TEST_NODE_BINARY="$package_dir/qbtc-node" \
  QBTC_TEST_TRANSFER_COLLECTOR="$package_dir/scripts/collect-testnet-transfer.py" \
  go test -tags=devnet_integration \
  -run '^(TestCommitMetricsBinary|TestPackagedHardKillRecovery|TestTransferBinaryNetwork)$' -count=1 -timeout=4m -v ./devnet
```

[Issue #73](https://github.com/qubitcdev-code/QBTC/issues/73) tracks candidate validation. [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24) tracks the outstanding independent operator evidence and public activation decision.

### Sustained Docker regression with testnet.7

On December 10, 2026, the exact signed Linux amd64 archive ran on the same disposable Apple Silicon VM used for testnet.6, with four vCPUs, 4 GiB of memory, Ubuntu 26.04.1 LTS, Docker Engine 29.10.1, and amd64 translation through Rosetta. A fresh genesis used four equal-power validators on an internal Docker bridge with no published ports. The first bootstrap observed blocks in the validator logs but timed out at the fixture RPC because the guest inherited an HTTP proxy. The timed run used a fresh fixture with direct RPC and the same load schedule as testnet.6.

All 1,018 scheduled transfers finalized in 1,801.189 seconds including drain, with 900 steady and 118 burst transfers and zero missed slots. The four validators stopped individually at minutes 6, 12, 18, and 24. During those outages, signed successor blocks from the three online validators confirmed 7, 8, 8, and 8 transfers, respectively. All four restarted validators reached the live height recorded at restart.

| Observation | testnet.6 | testnet.7 |
| --- | ---: | ---: |
| Confirmed transfers | 1,018 | 1,018 |
| Confirmation p50 / p95 / p99 | 2.5130 / 2.9662 / 6.6846 s | 2.5102 / 2.9574 / 5.8407 s |
| Validator CPU p95 range, share of one guest core | 4.72-5.17% | 4.74-5.14% |
| Maximum sampled validator RSS | 146.02 MiB | 150.83 MiB |
| Combined Docker JSON log growth | 11,779,122 bytes | 11,801,083 bytes |
| Restart-to-catch-up range | 1.805-2.209 s | 1.790-3.501 s |

All four testnet.7 endpoints authenticated identical state at execution height 1417. The manifest SHA-256 was `db368d360bbf380476ba4c91467070db8f268c31b70ce58833e369e414543276`. The AppHash was `945093f012991d05635b80206e7a1f71c07100a6e2e8d2045c631bf1536806a8` and the results hash was `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`. The audit verified every UTXO and owner balance. The 1,029 UTXOs totaled 98.618249999999999998 QBTC, and cumulative burned fees were 1.381750000000000002 QBTC, including 0.381750000000000000 QBTC in workload fees. The balances plus burned fees matched the 100 QBTC genesis supply.

A fresh observer from the signed Apple Silicon archive synced to height 1457 in 56.402 seconds, with voting power zero. Independent replay of the workload checkpoint at height 1417 took 18.088 seconds. The observer matched the four validator receipts and verified the inclusion of all 1,018 workload transfers across 889 heights. Both endpoints also authenticated the live observer snapshot at height 1491 with the same balance and fee totals.

The observer retained one four-vote commit and one three-vote successor from each outage. The packaged `commit-metrics` command confirmed the recorded block hashes and votes over 100 measurements per capture. The four-vote commit measured 13,488 protobuf bytes with a median full verification time of 0.194 ms. The four three-vote commits measured 10,150 to 10,155 bytes with medians of 0.149 to 0.152 ms. These timings cover full commit verification with the captured response and manifest already in memory. Follow the [commit measurement guide](testnet-deployment-measurements.md#commit-size-and-verification) to collect comparable captures.

Use the [Docker workload procedure](devnet-v2-docker.md#run-the-regression) with the verified testnet.7 Linux archive and its recorded SHA-256. The default schedule matches the original workload. Use the matching signed Apple Silicon package for the [fresh observer procedure](testnet-observer.md#start-and-verify). The network identities and timings depend on the fixture and host. The rehearsal ran in one physical failure domain. [Issue #75](https://github.com/qubitcdev-code/QBTC/issues/75) tracks this evidence. [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24) tracks independent operator acceptance and public activation.

### Local network partitions and recovery with testnet.7

The signed Apple Silicon archive passed the [loopback TCP relay rehearsal](devnet-quorum-matrix.md#p2p-partitions). The four original validator processes and signer identities remained in place throughout both partitions.

- In the 3:1 partition, exactly the three connected validators signed the transfer at height 12. The isolated validator stayed at height 7. All four endpoints authenticated the transfer and its state after reconnecting.
- In the 2:2 partition, all four nodes stayed at height 18 for 60.563 seconds across 75 observations after the 10-second drain. The fresh one-atomic-unit transfer entered the mempool and remained unconfirmed during the observation.
- Once the links were restored, that exact transfer finalized at height 19. The harness completed the four-node verification 11.325 seconds after healing. All endpoints reported AppHash `a9cf06da700e603f2d715d778b27d2ab66dd52da51a6d5b0e89e06bab900fa6a` and results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender held 98996999999999999999 atomic units and the recipient held 1000000000000000001 atomic units. The balances and the 3000000000000000 atomic units burned in fees reconciled to the 100 QBTC genesis supply.

The exact same binary passed all ten cases in the [four-validator quorum matrix](devnet-quorum-matrix.md#run). Each of the four single outages confirmed a fresh spend with three active validators. Every two-validator pair held both authenticated survivor heights throughout the full observation after draining prior votes. Restoring a third validator confirmed the original queued spend and a fresh fee-bearing spend. The recovered fourth validator matched the other endpoints at the agreed execution height. All cases authenticated the block, AppHash, results hash, and complete live UTXO set. Each final state retained 2 QBTC of cumulative burned fees, including the 1 QBTC funding fee.

| Case | Authenticated stall | Final execution height | Fourth validator recovery and verification |
| --- | ---: | ---: | ---: |
| `offline-1` | n/a | 8 | 3.051 s |
| `offline-2` | n/a | 8 | 2.513 s |
| `offline-3` | n/a | 8 | 3.247 s |
| `offline-4` | n/a | 8 | 1.877 s |
| `pair-1-2` | 60.025 s | 11 | 3.076 s |
| `pair-1-3` | 60.024 s | 10 | 3.466 s |
| `pair-1-4` | 60.021 s | 10 | 2.123 s |
| `pair-2-3` | 60.020 s | 11 | 2.792 s |
| `pair-2-4` | 60.012 s | 11 | 3.138 s |
| `pair-3-4` | 60.027 s | 11 | 2.488 s |

For both suites, verify and extract the exact Apple Silicon archive above. Set `QBTC_TEST_NODE_BINARY` to its executable for the Go matrix, and pass the archive path and its recorded SHA-256 to the TCP relay script. The fixtures generate disposable identities and separate homes on one host.

The instrumented tests also passed from the exact testnet.7 source revision `d56d5244ae21433541e9779d6576d994f7957edc`. They interrupted execution after a block decision, after ABCI finalization, after the durable ledger commit, and just before the CometBFT state write. Each case recovered the original transfer and fee at the same execution height. The height-zero genesis interruption passed as well. Use the [crash recovery command above](#local-abrupt-restart-with-testnet6) from the testnet.7 source revision for these five cases.

[Issue #79](https://github.com/qubitcdev-code/QBTC/issues/79) tracks the local fault evidence. Independent operator acceptance and public activation remain tracked in [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24).

### Mixed-platform shared genesis with testnet.7

The signed archive pair ran two native Apple Silicon validators and two Linux amd64 validators in the local ARM64 VM using Rosetta. All listeners used loopback. The Mac and Linux environments provisioned their own validators, then ran their bundled assemblers from the same public roster and wire v2 parameters. Both produced byte-identical manifests, engine genesis files, peer plans, and handoff receipts. The manifest SHA-256 was `b4d5b01ac21bf4406e2dbbb6854fc548f858e1a11c158f662634133df7e4bd2e`. The engine genesis SHA-256 was `a06cd5e303ccbb7cf273b2bfdcc8c7f671e15e1005d27ade63aa74efee709490` and the peer-plan SHA-256 was `2b92c8bec92138a375f09ecd566ee3fb23145cbfd20700be94610749ed9d558d`.

A 25 QBTC transfer finalized at height 5. A fresh non-signing Mac observer synced from genesis and verified the transfer. The bundled collector matched the Linux validator and observer proofs for that transfer, including the funding outpoint, recipient and change, and the 1 QBTC fee burn.

| Fault | Verified recovery |
| --- | --- |
| One Mac validator offline | Exactly the three live validators signed a one-atomic-unit transfer at height 11. The original Mac validator caught up and verified the receipt in 1.754 seconds. |
| One Linux validator offline | Exactly the three live validators signed a one-atomic-unit transfer at height 15. The original Linux validator caught up and verified the receipt in 1.847 seconds. |
| Both Linux validators offline | The two Mac validators held height 17 throughout 118 observations spanning 60.416 seconds after a 10-second drain. The queued transfer stayed unconfirmed until one Linux validator returned. |
| Both platforms recovered | Three validators signed the queued transfer at height 19. After the fourth returned, all four validator endpoints and the observer verified the same transfer and state. |

At height 19 the five endpoints agreed on AppHash `87b725e68d7e6eff08f534694ff91a36448942b31603d812b9ad004775fa4086` and results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender held 73999999999999999987 atomic units and the recipient held 25000000000000000003 atomic units. With 1000000000000000010 atomic units burned in cumulative fees, the balances reconciled to the 100 QBTC genesis supply.

To reproduce locally, verify both archives and use the [shared genesis procedure](testnet-shared-genesis.md#verify-and-rehearse) in each environment. Use SSH local forwards for the guest validators' loopback P2P and RPC listeners and remote forwards for the Mac validators' advertised loopback P2P endpoints. Assign each Mac validator a separate native P2P listen port behind a persistent local relay. This keeps its advertised port occupied while the validator restarts and avoids conflicts with the VM's automatic forwarding. Use the same peer plan on both sides. Provision a separate [observer](testnet-observer.md#start-and-verify), collect the [authenticated transfer](testnet-transfer.md#record-the-independent-rehearsal-evidence), and compare receipts at the same execution height after each restart.

This rehearsal used one physical Mac. [Issue #81](https://github.com/qubitcdev-code/QBTC/issues/81) tracks its results. [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24) tracks independent operator acceptance and public activation.

### Validator data-loss recovery with testnet.7

A disposable four-validator network on Apple Silicon used the signed testnet.7 archive to rehearse the [validator recovery procedure](testnet-validator.md#recover-lost-chain-data-with-an-intact-signer). The original validator stopped with its latest durable signing state. Its replacement started with a new home containing only the verified engine genesis and original P2P key. The remaining three validators confirmed another transfer while the original stayed offline. The replacement authenticated that transfer after replaying from genesis as an observer. It then stopped, restored the latest signer files, and resumed under the original P2P and validator identities.

In one run the saved signing height was 6, the observer authenticated the missed transfer at height 8, and the recovered validator contributed a verified vote at height 16. With a different validator offline, the recovered validator signed both the new transfer at height 18 and its successor at height 19.

| Field | Authenticated value |
| --- | --- |
| Transfer SHA-256 | `4c09e9c41435b535f62eead3db8a9b22676ebf0866fee6d2a1b968f1c4dea12e` |
| Block hash | `62f202f1aeabc7461f973a185f7f15c198d12c01cba87665640dcbecbeed0876` |
| AppHash | `fef43834a78932acb75efda4aad35ef8f8be5e1e11d76fd6364d750fc8e782fd` |
| Results hash | `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d` |

All four validators matched that checkpoint after the fourth returned. The sender retained 87 QBTC, the recipient held 10 QBTC, and 3 QBTC in cumulative fees reconciled the original 100 QBTC supply. The original stopped signer's state stayed byte-identical. [Issue #85](https://github.com/qubitcdev-code/QBTC/issues/85)

Verify the signed archive, extract it, and run the test from the repository root with `package_dir` set to the absolute extraction directory. The test creates a fresh isolated network on each run.

```sh
QBTC_TEST_NODE_BINARY="$package_dir/qbtc-node" \
  go test -tags=devnet_integration -run '^TestPackagedValidatorDataLossRecovery$' -count=1 -timeout=3m -v ./devnet
```

## v0.2.0-testnet.8 validation

The standard package workflow built signed Apple Silicon and Linux amd64 archives from reviewed main revision `28006e36058ca859fad880d2bc2d1e68e3b975f7`. Both archives include the [validator data-loss recovery procedure](testnet-validator.md#recover-lost-chain-data-with-an-intact-signer) and the guides for startup, observer sync, transfers, and shared genesis. The source changes since testnet.7 cover operator documentation, test harnesses, and packaging and verification tools.

| Field | Verified value |
| --- | --- |
| Main Ledger run | [48492964049](https://github.com/qubitcdev-code/QBTC/actions/runs/48492964049) |
| Native package rehearsals | [48493717369, attempt 1](https://github.com/qubitcdev-code/QBTC/actions/runs/48493717369/attempts/1) |
| Paired build attestation | [Job 148973116060](https://github.com/qubitcdev-code/QBTC/actions/runs/48493717369/job/148973116060) |
| Apple Silicon archive SHA-256 | `2e6f0b665fe75f4a650ec784917f7ed7d5a6c5ddad1e4d5aba472e4788e5b8c7` ([artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48493717369/artifacts/16374814660)) |
| Linux amd64 archive SHA-256 | `6cb99d5def3d4085ede26501ad9732c9c6a071ef10c30ac2f1782bba316b8ab9` ([artifact](https://github.com/qubitcdev-code/QBTC/actions/runs/48493717369/artifacts/16375409991)) |

Both official archives and checksum sidecars matched clean builds on a local Mac byte for byte. Each packaged operator guide matched the source at the pinned revision. The two downloaded attestation bundles were identical. [Offline verification](testnet-package.md#verify-retained-archives-offline) checked both file digests against the same signed statement and verified the source revision and run attempt without network access. The Actions artifacts expire on January 9, 2027 UTC.

Both hosted native package jobs passed the four binary rehearsals. The locally rebuilt Apple Silicon archive had identical bytes to the attested archive and passed the same tests on loopback.

| Check | Local Apple Silicon result |
| --- | --- |
| Authenticated commit measurement | Height 3, four votes, and 13,488 bytes of serialized protobuf |
| Transfer and observer replay | A 25 QBTC transfer and a one-atomic-unit transfer finalized. Four validators and the observer agreed at height 12. The final balances were 73999999999999999997 and 25000000000000000001 atomic units, with 1000000000000000002 atomic units burned in fees. |
| Abrupt recovery | All four validators retained the original transfer after SIGKILL, rejected a repeat spend, and verified a new spend at height 8. |
| Replacement from genesis | The replacement authenticated a missed transfer at height 8 while its saved signing position was at height 6. After restoring the latest signing state, it signed the fresh spend at height 14 and its successor at height 15 with a different validator offline. All four endpoints agreed on AppHash `6555d4e55d12c256e7424a63e6db1aa3d97a96e8b6a96dc111f97dd6e6ca0499` and results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`, with balances of 87 and 10 QBTC and 3 QBTC in cumulative fees. |

Run the four rehearsals from the reviewed source revision with `package_dir` set to the absolute path of the verified extraction.

```sh
QBTC_TEST_NODE_BINARY="$package_dir/qbtc-node" \
  QBTC_TEST_TRANSFER_COLLECTOR="$package_dir/scripts/collect-testnet-transfer.py" \
  go test -tags=devnet_integration \
    -run '^(TestCommitMetricsBinary|TestPackagedHardKillRecovery|TestPackagedValidatorDataLossRecovery|TestTransferBinaryNetwork)$' \
    -count=1 -timeout=4m -v ./devnet
```

Independent validator setup, agreement on network genesis, independent observer verification, deployment measurements, and public activation remain pending. [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24) · [Issue #87](https://github.com/qubitcdev-code/QBTC/issues/87)

### Sustained Docker workload and independent local observer with testnet.8

The signed Linux amd64 archive ran four validators on an internal Docker bridge with unpublished ports. The same Apple Silicon Mac and Linux VM used for testnet.7 ran the same workload. All 1,018 transfers finalized in 1,800.319 seconds including drain, with 900 steady transfers, 118 burst transfers, and zero missed slots. The harness stopped one validator at a time at minutes 6, 12, 18, and 24. The other three validators signed successors for 8, 7, 7, 7 transfers during the four respective outage windows.

| Observation | testnet.7 | testnet.8 |
| --- | ---: | ---: |
| Confirmation p50 / p95 / p99 | 2.5102 / 2.9574 / 5.8407 s | 2.5080 / 2.9619 / 6.2702 s |
| CPU p95 across validators, percentage of one core | 4.74-5.14% | 4.57-5.16% |
| Peak sampled validator RSS | 150.83 MiB | 145.84 MiB |
| Combined JSON log growth | 11,801,083 bytes | 11,794,239 bytes |
| Restart-to-catch-up range | 1.790-3.501 s | 2.224-2.247 s |

The four validators authenticated byte-identical snapshots at execution height 1,415. AppHash was `3212473e69737e85cb0e8df67346df8506c930ac9248cdcfe4e415322a8d5266` and the results hash was `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`. The 1,029 unspent outputs totaled 98.618249999999999998 QBTC. Cumulative fees of 1.381750000000000002 QBTC reconciled the unspent total to 100 QBTC. The workload itself burned 0.381750000000000000 QBTC.

A separate non-signing observer from the signed Apple Silicon archive synced from genesis to height 1,457 in 55.469 seconds over loopback forwards. It independently replayed the workload checkpoint in 17.989 seconds and matched every validator's snapshot receipt, all owner balances, and all 1,018 workload transaction hashes across 888 heights. Both endpoints authenticated its live snapshot at height 1,489 with the same unspent outputs and fee total.

Follow the [Docker workload procedure](devnet-v2-docker.md#run-the-regression) with the testnet.8 archive and recorded digest. Start a [fresh observer](testnet-observer.md#start-and-verify) using the signed Apple Silicon archive, and verify the retained checkpoint by replay and snapshot authentication. Group the confirmed transaction hashes by execution height from `transactions.jsonl`, then compare them with the hashes of the raw transaction bytes at those heights on the observer. Both environments ran on one physical Mac. [Issue #89](https://github.com/qubitcdev-code/QBTC/issues/89) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)

### Quorum recovery and P2P partitions with testnet.8

The exact signed Apple Silicon archive passed the [loopback P2P partition rehearsal](devnet-quorum-matrix.md#p2p-partitions) with the same four processes and signer identities throughout. In the 3:1 partition the three connected validators signed a new transfer at height 13 while the isolated validator stayed at height 7. The recovered validator authenticated the same transfer and execution after healing.

In the 2:2 partition, all four validators stayed at height 18 for 60.108 seconds across 74 observations after the 10-second drain. The fresh one-atomic-unit transfer remained unconfirmed throughout the split. After restoring the links, that exact transfer finalized at height 19. The four-way audit completed 8.652 seconds after healing. AppHash was `a2793afa02fd0e881983106c62494f98ae5f812831c3da42882e05553f6eba03` and the results hash was `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender had 98996999999999999999 atomic units and the recipient had 1000000000000000001 atomic units. The balances and the 3000000000000000 atomic units burned in fees reconciled to the 100 QBTC genesis supply.

The same packaged binary passed all ten cases in the [four-validator quorum matrix](devnet-quorum-matrix.md#run). Each individual outage confirmed a fresh transfer with three active validators. Across the six pairs, both survivors held their authenticated heights for 60.017 to 60.027 seconds after draining prior votes. Restoring a third validator confirmed the original queued spend and a new fee-bearing spend. Restoring the fourth produced the same authenticated block, AppHash, results hash, UTXO set, and fee accounting at each case's final checkpoint. Fourth-validator catch-up and authentication took 1.923 to 3.553 seconds across the ten cases.

| Case | Authenticated stall | Final execution height | Fourth validator recovery and verification |
| --- | ---: | ---: | ---: |
| `offline-1` | n/a | 8 | 3.553 s |
| `offline-2` | n/a | 8 | 2.537 s |
| `offline-3` | n/a | 8 | 2.316 s |
| `offline-4` | n/a | 8 | 1.923 s |
| `pair-1-2` | 60.027 s | 10 | 2.960 s |
| `pair-1-3` | 60.023 s | 11 | 2.798 s |
| `pair-1-4` | 60.021 s | 11 | 2.462 s |
| `pair-2-3` | 60.017 s | 11 | 2.727 s |
| `pair-2-4` | 60.027 s | 10 | 2.666 s |
| `pair-3-4` | 60.022 s | 10 | 2.171 s |

Run the documented commands from the harness checkout with the verified archive and digest above. Set `QBTC_TEST_NODE_BINARY` to the extracted Apple Silicon binary for the full matrix. Both rehearsals used separate disposable loopback fixtures on one Mac. [Issue #91](https://github.com/qubitcdev-code/QBTC/issues/91) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)

### Mixed-platform shared genesis with testnet.8

The signed archive pair ran two native Apple Silicon validators and two Linux amd64 validators under Rosetta in the local ARM64 VM. All listeners and tunnel endpoints used loopback. The bundled assemblers in both environments generated byte-identical manifests, engine genesis files, peer plans, and handoff receipts from the same public roster and wire v2 parameters. The manifest SHA-256 was `43f1696b4400f0c1d6270e5420b422003ae6dbe9efeeb01b3d19cdec80908c7b`. The engine genesis SHA-256 was `807acef87b9ee2faf6e46d152e990882069bad8d911ba09c01f4fa202bd2e966` and the peer-plan SHA-256 was `1ddb45fffd6e9a10b736ff3fc826d897e46752f26c63464d2e855f798192672e`.

A 25 QBTC transfer finalized at height 5. A fresh non-signing Apple Silicon observer verified it after syncing from genesis. The packaged collector authenticated the same transfer, funding outpoint, recipient and change, and 1 QBTC fee burn through the observer and a Linux validator.

| Scenario | Verified result |
| --- | --- |
| One Mac validator offline | The three live validators signed the new spend at height 11. The original Mac validator caught up and verified the receipt in 2.018 seconds. |
| One Linux validator offline | The three live validators signed the new spend at height 13. The original Linux validator caught up and verified the receipt in 1.880 seconds. |
| Both Linux validators offline | The two Mac validators held height 15 over 117 observations spanning 60.030 seconds after the 10-second drain. The queued transfer remained unconfirmed. |
| Mixed quorum restored | One Linux validator returned and three validators confirmed the original queued transfer at height 17. After the fourth returned, all four validators and the observer authenticated the same execution. |

The five endpoints agreed on transfer `aa6c32ca6f248b2240ef7e1e9c16a998269a9a8ac7458a0eda7ef72fab427206`, block hash `72c86430bd51c416b9fc46c4c65fc9b5eeadda0763121d898f02cf8654607745`, AppHash `418237320c3009ba5d862312f1fec70405afb7bdde1d724a523113ab18c48935`, and results hash `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d`. The sender held 73999999999999999987 atomic units and the recipient held 25000000000000000003 atomic units. With 1000000000000000010 atomic units burned in cumulative fees, both balances reconciled to the 100 QBTC genesis supply.

Use the verified testnet.8 archives and the [mixed-platform reproduction steps](#mixed-platform-shared-genesis-with-testnet7). The two runtime environments shared a single physical Mac. [Issue #93](https://github.com/qubitcdev-code/QBTC/issues/93) · [Independent operator prerequisites](https://github.com/qubitcdev-code/QBTC/issues/24)
