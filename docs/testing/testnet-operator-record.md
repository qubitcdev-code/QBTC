# Independent testnet rehearsal record

Copy this record for one rehearsal. Keep the same verified candidate and agreed network throughout the record. Mark each gate PASS, FAIL, or PENDING and link the evidence that supports the result. Record a reason for any FAIL or PENDING row. Record public validator identities and the approved public evidence files. Keep wallet keys, validator signing keys, signing state, and private node configuration with their operators.

## Candidate and common genesis

| Field | Value or evidence |
| --- | --- |
| Candidate version and full source revision | |
| Attested workflow run attempt | |
| Linux amd64 and Apple Silicon archive SHA-256 values | |
| Archive and paired provenance verification output | |
| Agreed UTC genesis time and chain ID | |
| Agreed manifest, engine genesis, and peer-plan SHA-256 values | |
| Link to the approved public genesis and handoff | |
| Test wallet funding outpoint and amount in atomic units | |

Confirm archive identity before extraction and compare the agreed manifest and peer-plan digests through a trusted channel. [Candidate verification](testnet-package.md#verify-retained-archives-offline) · [Shared genesis assembly](testnet-shared-genesis.md#verify-and-rehearse)

## Validator roster

Fill one row per separately operated validator. Attach the matching public identity and evidence that each advertised P2P endpoint was reachable from the other operators. Record the archive digest for the platform each operator ran.

| Validator | Public identity record and P2P node ID | Advertised P2P endpoint | Target and archive SHA-256 | Reachability and manifest acknowledgment |
| --- | --- | --- | --- | --- |
| 1 | | | | |
| 2 | | | | |
| 3 | | | | |
| 4 | | | | |

## Startup, transfer, and observation

| Item | Value or evidence |
| --- | --- |
| Startup and sync | Four validator status receipts with chain ID and sync state |
| Fresh observer | Independent non-signing observer, initial empty home, source peers, and replayed height |
| Exact submitted transfer | Submission receipt, transport hash, transaction ID, and ordered consumed outpoints |
| Finality and state | Execution height, block hash, signed successor height, AppHash, and results hash |
| Accounting | Verified recipient and change outputs, previous outpoints consumed, and burned fee in atomic units |
| Endpoint agreement | Reference and observer receipts at the same execution height |
| Fault and recovery | Observed validator exits, finality or stall, restored signing identities, and same-height receipts after recovery |

Use the independent observer's replay and the packaged collector against the reference endpoint. Retain the raw evidence needed to reproduce the comparisons. [Observer sync and verification](testnet-observer.md#start-and-verify) · [Transfer evidence collector](testnet-transfer.md#record-the-independent-rehearsal-evidence)

## Deployment measurements

Keep the environment, workload, observation intervals, and raw measurements with the authenticated transfer. [Measurement procedure](testnet-deployment-measurements.md)

| Measurement | Value or evidence |
| --- | --- |
| Host or container roles and platform | |
| Transfer admission, signed successor observation, and full verification times | |
| Fresh observer catch-up to the fixed signed target | |
| Serialized commit size, vote count, verification samples, median, and p95 | |
| CPU and resident memory with sampling intervals | |
| Log bytes and chain data growth | |

## Gate review

| Gate | Status | Evidence or remaining input |
| --- | --- | --- |
| Independently operated validator setup | PENDING | |
| Acknowledged common genesis and funded test wallet | PENDING | |
| Independent startup, observer sync, and authenticated transfer | PENDING | |
| Deployment fault, recovery, and resource measurements | PENDING | |

Link the completed record from [Issue #24](https://github.com/qubitcdev-code/QBTC/issues/24). Record the review and activation decision separately in the [readiness record](public-testnet-readiness-v2.md#release-gates).
