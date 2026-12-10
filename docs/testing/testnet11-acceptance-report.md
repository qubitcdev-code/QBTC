# Testnet.11 acceptance report

This report applies the numbered [devnet acceptance cases](devnet-acceptance-v0.1.md#4-functional-and-safety-cases) to [wire v2](../protocol/devnet-v2.md) and the signed `v0.2.0-testnet.11` candidate. Amounts use 18 decimals, and REC-06 expects ABCI `AppVersion = 2`. All network runs used disposable fixtures. Independent deployment gates are tracked separately below.

## Evidence and reproduction

- **Candidate.** Built from `fdc5c79cfecb406f3e07892f18c1116c02fceb9b` using CometBFT v0.40.1. The [candidate record](public-testnet-readiness-v2.md#v020-testnet11-validation) contains the attested archive digests, native rehearsals, and offline verification procedure. The [build and attestation workflow](https://github.com/qubitcdev-code/QBTC/actions/runs/48549573318/attempts/1) ties both archives to the same revision.
- **Deterministic and instrumented tests.** Run the [Ledger workflow](../../.github/workflows/ledger.yml) from a checkout containing this report. The checked-in [genesis vector](../../genesis/testdata/devnet-v2-vector.json) and [transfer vector](../../testdata/transfer-v2.json) provide fixed fixture identities, expected records, transaction bytes, and hashes. The Go suite checks their use by the node. The [Python vector checker](../../scripts/check-transaction-vector.py) independently reconstructs encodings and hashes. OpenSSL 4.1.0 verified the wire v2 signature using its ML-DSA implementation. The process-level crash hooks and the storage fault injector run from source.
- **Archive acceptance.** The full outage matrix used the exact signed Apple Silicon archive, SHA-256 `68f6ecbd218ccafdd01c752ee8140d800fe17a16aea19f521303cff89aaea619`, with the [matrix harness](../../devnet/recovery_matrix_test.go) from `ace890ae4758c4eadd1dcd38e828c08c50ace28c` and Go 1.27.4. This is the exact harness checkout recorded by the run. Its tree matches reviewed main revision `afbe5855bd5b4ac4346e66166f084fa9de6d21f2`. It used the packaged consensus profile on loopback. Follow the [full-duration matrix procedure](devnet-quorum-matrix.md#run) and retain its JSON lines. Each case emits its actual network ID, transaction body and transport IDs, execution height, block and application hashes, result hash, and fee total. Dynamic validator identities and genesis times give each run its own block and state hashes.

Run the independent vector checks from the repository root with an OpenSSL executable that supports ML-DSA-65:

```sh
python3 scripts/check-genesis-vector.py
python3 scripts/check-transaction-vector.py --openssl /path/to/openssl
```

## Local functional and safety cases

| ID | Status | Expected and observed evidence |
| --- | --- | --- |
| GEN-01 | PASS | [`TestDevnetGenesisVector`](../../genesis/manifest_test.go) matched the declared network, four validator identities and powers, genesis outpoint, supply, and height-zero AppHash. [`TestValidatorBinaryNetwork`](../../devnet/validator_binary_test.go) used the signed archive to authenticate heights 1 and 2 from all four endpoints before the first transfer. Their identities and unit voting powers matched the manifest, and replay and RPC agreed on the initial allocations and supply with zero fees. |
| GEN-02 | PASS | [`TestManifestNetworkIdentity`](../../genesis/manifest_test.go) reserialized the fixture and confirmed identical canonical bytes, network ID, and chain ID. |
| GEN-03 | PASS | The same test changed allocation amount and order, a validator key, genesis time, and a consensus parameter individually. Each change produced a distinct network ID and chain ID. |
| GEN-04 | PASS | [`TestRejectInvalidManifest` and `TestParseCometGenesis`](../../genesis/manifest_test.go) rejected duplicate properties and validator identity, wrong power, invalid amounts, unknown fields, and inconsistent engine genesis. |
| TX-01 | PASS | [`TestBaselineTransfer` and `TestOrderedExecution`](../../ledger_test.go) verified a 100 QBTC input yielded 10 QBTC to Bob and 89 QBTC in change with 1 QBTC burned. The next, zero-fee spend yielded 98 QBTC to Bob and 1 QBTC in change. Unspent outputs and burned fees accounted for the original 100 QBTC in both cases. |
| TX-02 | PASS | [`TestOrderedExecution`](../../ledger_test.go) spent the two parent outputs with separate Alice and Bob witnesses, then checked the exact recipient and change outputs. The [16-input signed-package run](public-testnet-readiness-v2.md#local-rolling-upgrade-from-testnet10-to-testnet11) verified the original input order and checked that 15 inputs could not fund the same payment. |
| TX-03 | PASS | [`TestTransactionRejections` and `TestWitnessBindsInputPosition`](../../transaction_test.go) rejected altered network, version, input position and outpoint, recipient or amount, and referenced-output data. Durable records and fees remained unchanged. |
| TX-04 | PASS | [`TestTransactionRejections`](../../transaction_test.go) rejected wrong owners and context, malformed or altered public keys and signatures, and truncated key and signature lengths. Durable state remained unchanged. |
| TX-05 | PASS | [`TestTransactionRejections`](../../transaction_test.go) rejected duplicate inputs and conflicting spends in one block. [`TestOrderedExecution`](../../ledger_test.go) rejected a rebroadcast against a spent input. The failed block cases kept all durable records and fees. |
| TX-06 | PASS | [`TestTransactionRejections` and `TestBlockLimits`](../../transaction_test.go) rejected invalid counts, truncated and trailing bytes, unknown conditions, and blocks over the byte or input limit. The [signed backlog run](public-testnet-readiness-v2.md#multi-input-backlog-and-block-input-budget) committed 192 inputs over two blocks of 128 and 64. |
| TX-07 | PASS | [`TestTransactionRejections`](../../transaction_test.go) and [`TestRejectBurnedFeeOverflowBeforeApplying`](../../ledger_test.go) cover zero output, overspend, monetary-bound and intermediate overflow rejections, with no state changes. |
| TX-08 | PASS | [`TestOrderedExecution`](../../ledger_test.go) rejected child-before-parent without changing the ledger, then committed parent-before-child with the expected two outputs. |
| TX-09 | PASS | [`TestBaselineTransfer` and `TestOrderedExecution`](../../ledger_test.go) checked an exact replay and alternate valid witnesses for one body. Proposal filtering picked one witness set, and a block containing both was rejected without mutation. |
| TX-10 | PASS | [`TestOrderedExecution`](../../ledger_test.go) observed identical body IDs and different transport IDs for valid alternate witnesses, and filtered a transaction with invalid authorization for the same body. |
| APP-01 | PASS | [`TestProposalBudgetAndIsolation`, `TestABCICommitBoundaryAndReplay`](../../abciapp/app_test.go), and [`TestOrderedExecution`](../../ledger_test.go) exercised abandoned, competing, repeated, and rejected proposals with unchanged durable commitments and records before commit. |
| APP-02 | PASS | [`TestOrderedExecution`](../../ledger_test.go) filtered conflicting or invalid candidates. [`TestABCICommitBoundaryAndReplay`](../../abciapp/app_test.go) and [`TestCommitCrashRecovery`](../../devnet/commit_crash_test.go) checked agreement between proposal validation, committed execution, and replayed state. |
| APP-03 | PASS | [`TestAppHashIndependentOfOutputInsertionOrder`](../../ledger_test.go) committed disjoint spends in opposite orders in two databases and reopened both. Their UTXOs and AppHash matched at height 1, with 3 QBTC burned in each. |
| APP-04 | PASS | [`TestValidatorBinaryNetwork`](../../devnet/validator_binary_test.go) and [`TestAuthenticatedSnapshot`](../../devnet/snapshot_test.go) checked the height-1 result and the height-2 commitments, including the exact prior block link. The [signed transfer receipts](public-testnet-readiness-v2.md#v020-testnet11-validation) verified the same height convention for nonempty blocks. |
| APP-05 | PASS | [`TestResultCommitment`](../../devnet/verify_test.go) checked ordered result count, success formatting, the engine empty result hash, and rejection of nil results, unexpected code, gas, or data. The [commit recovery test](../../devnet/commit_crash_test.go) compared the recovered and original ABCI results for the same decided transaction. |
| APP-06 | PASS | [`TestCommitCrashRecovery`](../../devnet/commit_crash_test.go) matched recovered results and commitments to the original execution and independently replayed the state from genesis. [`TestResultCommitment`](../../devnet/verify_test.go) changed only committed result data, observed a different engine results hash, and rejected the changed result. |
| FIN-01 | PASS | [`TestFullCommitVerification`](../../devnet/verify_test.go) accepted four valid block votes and three valid block votes plus one canonical absent slot. |
| FIN-02 | PASS | [`TestFullCommitVerification` and `TestRejectCommitOutsideTrustedContext`](../../devnet/verify_test.go) rejected insufficient votes, compact or malformed slots, unknown or misplaced signers, invalid flags or signatures, altered height, round, and block ID, and correctly signed evidence for the wrong chain or height. |
| FIN-03 | PASS | [`TestVerifyTransactionBindsCommittedData`](../../devnet/verify_test.go) checked the exact raw transaction and both IDs against the verified header's data root. It rejected wrong proofs and valid commits for unrelated or empty blocks. |
| FIN-04 | PASS | [`TestFullCommitVerification`](../../devnet/verify_test.go) accepted three block votes plus a valid signed nil vote, and rejected insufficient block votes or an invalid last block or nil signature. |
| FIN-05 | PASS | [`TestAuthenticatedSnapshot`](../../devnet/snapshot_test.go) and [`TestTransferBinaryNetwork`](../../devnet/transfer_binary_test.go) compared replay and complete state evidence with the signed successor's AppHash, results hash, and prior-block link. The [fresh observer rehearsal](public-testnet-readiness-v2.md#sustained-docker-workload-with-testnet11) authenticated the retained checkpoint independently. |
| FIN-06 | PASS | [`TestAuthenticatedSnapshot`](../../devnet/snapshot_test.go) rejected substitutions of the amount, owner, output set, supply, fees, height, network, prior block, and results evidence. The output checks bind derived balances. |

## Local availability and recovery cases

| ID | Status | Expected and observed evidence |
| --- | --- | --- |
| NET-01 | PASS | Each of the ten [matrix cases](../../devnet/recovery_matrix_test.go) started from fresh genesis. All four endpoints reached at least height 5 and authenticated the baseline transfer before injecting a fault. |
| NET-02 | PASS | After each of the four individual shutdowns, the three running validators finalized the exact new transfer within 60 seconds. They agreed on consumed inputs, outputs, burned fees, and the signed successor's commitments. |
| NET-03 | PASS | Each of the six pairs left two processes running. After a 10-second drain, both authenticated heights stayed fixed for at least 60 seconds. The newly admitted transfer remained unconfirmed. |
| NET-04 | PASS | Restarting a third validator with its existing ledger and signer state finalized the pending transfer and a new transfer within 120 seconds. The three validators authenticated the exact bytes and resulting inputs, outputs, fees, and successor commitments. |
| NET-05 | PASS | After the last validator returned, all four endpoints matched an agreed execution height, block hash, AppHash, results hash, and replayed UTXOs and fees within 120 seconds. |
| REC-01 | PASS | The [testnet.10 to testnet.11 rolling upgrade](public-testnet-readiness-v2.md#local-rolling-upgrade-from-testnet10-to-testnet11) retained each validator home, P2P identity, and signing state. [`TestValidatorBinaryNetwork`](../../devnet/validator_binary_test.go) checked the persisted signing position and verified a new vote from the restarted validator. |
| REC-02 | PASS | [`TestFourValidators`](../../devnet/network_test.go) stopped and restarted all four nodes with preserved files and confirmed a new transfer. The signed [packaged hard-kill case](../../devnet/restart_binary_test.go) also recovered after killing all four processes. |
| REC-03 | PASS | [`TestCommitCrashRecovery`](../../devnet/commit_crash_test.go) terminated a process after decision, after execution before application commit, after ledger commit before reply, and before engine state save. Recovery and replay agreed with the reference run on the ordered result, results hash, AppHash, and one spend and fee burn. |
| REC-04 | PASS | [`TestBaselineTransfer`](../../ledger_test.go) accepted the exact durable block again and rejected a different hash and different transaction data for that height. Reopening and replay preserved the committed state. |
| REC-05 | PASS | [`TestValidatorRejectsConflictingVoteAfterReopen` and `TestValidatorRestoresSignedProposal`](../../cmd/qbtc-node/validator_test.go) verified safe reuse of a persisted signature and refusal to sign a conflicting message at the same protected position. |
| REC-06 | PASS | [`TestGenesisCrashRecovery`](../../devnet/commit_crash_test.go) tested process death after the durable height-zero write and repeated initialization on restart. [`TestWritePhaseRecovery`](../../storage_fault_test.go) exercised interrupted genesis writes. [`TestABCICommitBoundaryAndReplay`](../../abciapp/app_test.go) checked repeated initialization, retained allocations and hash, and wire v2 AppVersion. |
| REC-07 | PASS | [`TestGenesisGuards`](../../transaction_test.go), [`TestBaselineTransfer`](../../ledger_test.go), and [`TestABCICommitBoundaryAndReplay`](../../abciapp/app_test.go) rejected changed or inconsistent initialization and a late InitChain attempt, with the original ledger retained. |

### Signed archive outage measurements

Elapsed times include harness verification. For single-validator outages the timing starts after the node stops. For pair outages it starts when the third validator is restarted and ends at verification of the fresh transfer. The final catch-up timing starts when the fourth validator is restarted and ends when all four authenticated views agree.

| Validators stopped | Stall observed | Durable fresh transfer | Successor verified | Final catch-up | Agreed execution height |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 | — | 6.846 s | 6.929 s | 2.816 s | 8 |
| 2 | — | 6.817 s | 6.899 s | 2.642 s | 8 |
| 3 | — | 2.585 s | 2.669 s | 2.113 s | 8 |
| 4 | — | 6.825 s | 6.908 s | 1.866 s | 8 |
| 1, 2 | 60.017 s | 12.195 s | 12.278 s | 3.164 s | 11 |
| 1, 3 | 60.028 s | 11.487 s | 11.568 s | 3.352 s | 11 |
| 1, 4 | 60.012 s | 11.877 s | 11.957 s | 2.626 s | 11 |
| 2, 3 | 60.017 s | 11.387 s | 11.469 s | 2.752 s | 11 |
| 2, 4 | 60.024 s | 11.683 s | 11.767 s | 3.598 s | 11 |
| 3, 4 | 60.022 s | 10.165 s | 10.249 s | 2.483 s | 10 |

Across all ten cases, the final fixture still accounted for the same 100 QBTC genesis supply, including the cumulative fee burn of 2 QBTC. Each endpoint independently replayed the agreed execution height and authenticated the signed successor. For example, after restoring validators 1 and 2, the four endpoints matched execution height 11:

| Field | Observed value |
| --- | --- |
| Network ID | `6c5271ed3a446f87d93e4e4aff3a756635b1f0b8d61b31c2075eea561f566a14` |
| Fresh transfer body ID | `f16e7ea566077954ed31a60aa7adbe059772dccc8c299ca24c2ec99cf7a7e551` |
| Fresh transfer transport ID | `97548fe96663b3654956a42a06aa78fdbc8638f9314fba4e4ca69a9f94f7be51` |
| Block hash | `436a19442b531fa700e0b10a0a811348761d745f4db8fc82fd1d057694e01a3c` |
| AppHash | `8013ed21b3ec4c13a85340d6738b6741620d0ed271bb06fff3f1e6604d474e65` |
| Results hash | `6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d` |
| Cumulative burned fees | `2000000000000000000` atomic units |

## Completion status

All 38 numbered cases passed in the local acceptance scope. The archived package, reviewed fixtures, workflows, and reproduction commands above identify the evidence for each case.

| Independent deployment prerequisite | Status |
| --- | --- |
| Operator validator identities and reachable endpoints | PENDING |
| Shared genesis manifest acknowledged by the operators | PENDING |
| Independent observer sync, transfer, and authenticated state report | PENDING |
| Cross-host fault, recovery, and workload measurements | PENDING |

[Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24) tracks these prerequisites. Public activation is deferred.
