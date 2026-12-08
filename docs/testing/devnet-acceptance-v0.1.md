# QBTC Devnet Acceptance Plan

Status: Draft for review

Document revision: 0.3

Protocol: [Minimal Devnet Protocol, wire version 1](../protocol/devnet-v0.1.md)

## 1. Acceptance levels

The documentation PR passes when the protocol and tests are internally consistent, proposed defaults are identified, and remaining implementation gates are explicit.

The executable milestone passes only after the fixtures, cryptographic vectors, implementation, and integration evidence below are available. A test marked pending does not count as passing. Fixed-validator acceptance establishes the initial BFT devnet milestone. Public-chain staking and economic security require subsequent milestones.

## 2. Reproducible harness

- Build from a recorded source commit using pinned module versions and checksums.
- Run four independent validator processes with separate ports, databases, consensus keys, signing-state files, and logs.
- Bind the local test network and RPC interfaces to loopback. Use temporary directories and disposable test keys.
- Record operating system, CPU architecture, Go version, engine version, genesis-manifest hash, derived chain ID, effective consensus profile, and timeout settings.
- Start from clean state, then run scenarios while retaining data and signer state for recovery tests.
- Disable pruning and snapshot-based synchronization. Exercise replay-based catch-up.
- Use reproducible test-only key seeds for vectors. Label and isolate them from usable wallet material.
- Provide equivalent documented commands for build, initialize, start, stop, transfer, query, verify commit, and run acceptance scenarios.

Use the linked operator guides for the supported node commands. The [public testnet readiness record](public-testnet-readiness.md) identifies the tested candidate and tracks pending external evidence.

## 3. Deterministic fixtures and vectors

Before implementation acceptance, check in a complete engine consensus-profile fixture and genesis manifest. A suggested accounting fixture credits Alice with 100 QBTC and gives the four validators distinct consensus keys. Voting power is configured independently of these transfer funds.

The baseline transfer spends Alice's 100-QBTC output into 10 QBTC for Bob and 89 QBTC for Alice. The remaining 1 QBTC is burned. Expected balances are Alice 89, Bob 10, and cumulative burned fees 1 QBTC. A separate zero-fee case must also pass.

Publish exact bytes and expected values for all of the following:

| Vector | Required fields |
| --- | --- |
| Genesis | Input JSON, JCS bytes, network ID, derived chain ID, genesis transaction ID, initial UTXOs, initial state hash |
| Ownership | Packed public key and expected owner ID |
| Transfer | Body bytes, previous outputs, each spend message and context, deterministic signatures, complete transaction bytes, both IDs |
| State transition | Starting UTXOs, ordered transactions, resulting UTXOs, burned fees, execution height, resulting state hash, ordered ABCI result bytes, results hash, and the H+1 commitments |
| Rejection | Malformed bytes or mutated fields, starting state, expected rejection category, unchanged state |

Vector review MUST independently check field offsets, lengths, endian conversions, arithmetic, and SHA-256 results. At least one interoperability check must verify FIPS 204 signatures with an independent implementation or recognized known-answer vectors. Recomputing every expected value through the same production helper is insufficient independent evidence.

## 4. Functional and safety cases

| ID | Scenario | Pass condition |
| --- | --- | --- |
| GEN-01 | Initialize all validators | Identical network identity, validator membership/power, initial UTXOs, supply, and state hash |
| GEN-02 | Reformat JSON | Whitespace and object-property ordering preserve the canonical manifest identity |
| GEN-03 | Change semantic genesis data | A changed allocation, validator, time, or consensus parameter produces a different network ID and chain ID |
| GEN-04 | Reject invalid genesis | Duplicate properties/keys/validator addresses, wrong powers, invalid amounts, unknown fields, and inconsistent engine genesis are rejected |
| TX-01 | Baseline and zero-fee transfers | Expected UTXOs and burned fees, with the monetary invariant preserved |
| TX-02 | Multiple owners and inputs | All inputs are independently authorized, correct change is created |
| TX-03 | Tamper with authorization | Changes to network ID, version, input position/outpoint, output amount/owner, or referenced-output data fail authorization or validity |
| TX-04 | Wrong key or signature | Wrong owner, wrong context, wrong signature, and signature/public-key length errors are rejected |
| TX-05 | Conflicting spends | Duplicate inputs, spent inputs, and two block transactions spending the same output are rejected |
| TX-06 | Encoding and resource limits | Counts, lengths, truncation, trailing bytes, unsupported conditions, per-block bytes, and authorization budget are enforced |
| TX-07 | Arithmetic boundaries | Zero output, overspend, excessive values, and any intermediate overflow are rejected |
| TX-08 | Ordered dependencies | Parent followed by child is valid during proposal execution, reversed order is invalid |
| TX-09 | Repeated submission | Exact rebroadcasts and alternate valid witnesses for the same body have at most one ledger effect |
| TX-10 | Identifier behavior | Witness mutation preserves QBTC tx_id, changes transport_id, and cannot bypass authorization |
| APP-01 | Proposal isolation | Rejected, abandoned, repeated, and competing proposals leave durable state unchanged |
| APP-02 | Shared execution rules | Preparation filters conflicts, validation rejects invalid proposals, and replay agrees with execution |
| APP-03 | Deterministic state | Different database insertion orders yield identical sorted-state commitments |
| APP-04 | Height and result commitments | Queries identify execution height H, and header H+1 contains the expected AppHash and LastResultsHash, including H = 1 |
| APP-05 | ABCI result conformance | Exactly one non-nil result per transaction in block order has the fields required by protocol section 9.1. Empty blocks have the engine-defined empty results hash. Wrong counts, nonzero gas, and nonempty Data are rejected by the conformance checker |
| APP-06 | Result replay consistency | Original execution, recovery, and replay produce identical ordered result bytes and results hashes. Mutating one committed result field changes the expected hash and is detected even when the UTXO state is unchanged |
| FIN-01 | Valid finality proof | Full verification accepts four valid block votes or three valid block votes plus one correctly encoded absent slot in the four-slot engine representation |
| FIN-02 | Invalid finality proof | Two block votes, a compact three-slot commit, duplicate or wrong-slot signers, unknown validators, malformed absent slots, invalid flags, invalid signatures in any non-absent slot, wrong chain IDs, and modified height/round/block IDs are rejected |
| FIN-03 | Transaction evidence | The exact submitted bytes, identifiers, and inclusion proof are bound to DataHash in the verified header. A valid commit for an empty or unrelated block and a mismatched transaction proof are rejected as confirmation of the submitted transfer |
| FIN-04 | Nil votes and complete verification | Three valid block votes plus one valid signed nil vote pass. Two block votes plus a signed nil and an absent slot fail. Three valid block votes plus an invalid fourth block or nil signature fail, including when the invalid slot is last |
| FIN-05 | Authenticated state evidence | Replay and complete-snapshot verification agree on the transfer postconditions at H. The snapshot hash matches H+1 AppHash, the prior-block link matches the full H block ID, and LastResultsHash matches the required result commitment |
| FIN-06 | State-evidence substitution | Valid headers paired with modified, omitted, added, or duplicate UTXOs, incorrect balances, altered burned fees, a wrong height/network, a different prior-block link, or a mismatched result commitment are rejected |

Each rejected transaction/proposal test compares before-and-after state and burned fees. Matching error text alone is insufficient.

## 5. Fault and recovery scenarios

The following timing bounds are local harness defaults. Each run records actual elapsed time. Timeout failures require diagnosis and preserve logs. Increasing a limit requires a documented reason and another run. These observations are not a proof of general liveness.

| ID | Scenario | Procedure and pass condition |
| --- | --- | --- |
| NET-01 | Healthy baseline | Confirm at least 5 successive blocks and fresh transfers before injecting faults |
| NET-02 | One validator offline | Repeat for each validator. After its process has stopped, create and submit a fresh transfer. Within 60 seconds, verify inclusion of those exact bytes in a new finalized block and the expected durable recipient, change, input-consumption, and burned-fee postconditions on the three survivors. An empty or unrelated block cannot satisfy the case |
| NET-03 | Quorum loss | Repeat for all 6 pairs. Retain exactly 2 running validators. Wait 10 seconds for previously signed traffic, record each survivor's height, then observe 60 seconds with no higher valid commit. Fresh transfers submitted after shutdown remain unconfirmed |
| NET-04 | Quorum restoration | Restore one stopped validator with its original data and signer state. Within 120 seconds, verify a fresh transfer's exact-byte inclusion, finalized block, and durable recipient, change, input-consumption, and burned-fee postconditions |
| NET-05 | Lagging validator | Restore the fourth validator and allow at most 120 seconds to catch up to an agreed target height. Compare the same-height block and state snapshots on all nodes |
| REC-01 | Individual restart | Restart each validator with preserved files. Balances, durable height, and signature protection survive |
| REC-02 | Whole-network restart | Stop and restart all processes with preserved state. Recover history and confirm a new transfer |
| REC-03 | Crash boundaries | Inject process termination after block decision, after execution but before application commit, after durable commit before reply, and before engine-state update. Recovery reproduces the same state, result list, and results hash with no repeated spend or burn |
| REC-04 | Conflicting replay | A different block presented for an already-durable height is rejected without ledger mutation |
| REC-05 | Signer persistence | A repeated request for the same signed consensus message remains safe, while a conflicting message at the same protected signing position is refused, including after restart |
| REC-06 | Height-zero initialization recovery | Terminate during genesis initialization and after its durable write but before the response or first block. Repeat InitChain at height 0, including after a full process restart. Recover either a clean uninitialized database or the complete initial state, with identical allocations, supply, marker, and initial hash, and AppVersion 1 |
| REC-07 | Initialization guards | A changed manifest or inconsistent request against an initialized database is rejected without mutation. InitChain after a positive execution height cannot reset allocations or balances |

Commit inspection must account for blocks signed before the fault but delivered afterward. The harness must distinguish delayed delivery from a new quorum formed after the fault. Bytes accepted by a local transaction pool are never sufficient evidence of finality.

For same-height comparisons, use the recorded execution snapshot for an agreed height or stop the network after capture. Comparing each node's moving latest height can produce misleading mismatches.

After NET-02 and NET-04 meet their local durable-execution conditions, also complete FIN-05 using the following header to anchor the resulting state. The stated transfer timeout measures finalized inclusion and durable execution. Record the additional state-evidence completion time separately. Do not spend the target outputs again before capturing the tested state. Construct each scenario from currently unspent test funds, and compare postconditions at the same execution height.

## 6. Evidence and completion report

For each case, record the test ID, source commit, fixture identity, expected result, observed result, status, and artifact locations. Record transaction IDs and transport IDs, block heights/hashes, commit proofs, state hashes, UTXO snapshots, burned fees, node exits/restarts, and relevant logs. Exclude secrets except explicitly labeled disposable vector seeds.

The completion report MUST identify all PASS, FAIL, and PENDING cases. A clean rerun MUST reproduce the accounting and deterministic outputs. Any failure or pending mandatory case prevents executable-milestone acceptance.

The implementation also needs continuous integration for deterministic vectors and ledger validation. Process integration tests should run on Linux and be reproduced on the development machine.

Recommended follow-up tests include a 3/1 partition that progresses on the quorum side, a 2/2 partition that stalls after in-flight decisions, convergence after healing, and a 30-minute mixed workload with controlled restarts and periodic monetary-invariant checks. These extend the initial local-process failure milestone and should be tracked separately when their tooling is available.

## 7. Current review gates

The integration baseline uses CometBFT v0.40.1 and provides versioned [genesis](../../genesis/testdata/devnet-v0.1.json) and [transfer](../../testdata/transfer-v1.json) fixtures. The [Ledger workflow](../../.github/workflows/ledger.yml) checks both vectors, runs the packages under the Go race detector, exercises bbolt write faults, and runs the four-validator, block and genesis recovery, observer, validator binary, and transfer binary integration tests.

| Area | Evidence established | Remaining gate |
| --- | --- | --- |
| Ledger and finality | Wire and genesis vectors, ordered transfer execution, independent commit verification, and application and result hashes anchored in the signed successor header. Replay and complete-snapshot verification agree on transfer-height AppHash and result hash, and reject substituted evidence | Record implementation evidence for all mandatory cases in the completion report |
| Validator availability | All four single-validator outages and six quorum-loss pairs passed the [full-duration fault matrix](devnet-quorum-matrix.md). Each restored network agreed at one verified execution height. The signer and whole-network restart tests also passed | Repeat on the agreed cross-host deployment |
| Operator transfer | Two CLI-generated wallets, a genesis allocation, a transfer sent through a validator, and independent verification of both owners' resulting outputs and one fee burn through a fresh observer. Reproduce using the [test transfer guide](testnet-transfer.md) | Repeat with the release binary, agreed testnet manifest, and an external operator |
| Commit recovery | The process harness checks all four decided-block boundaries and height-zero restart after durable InitChain. The storage tests cover termination during the genesis write. Recovered application state, result commitments, and fee accounting match reference execution | Record run artifacts in the candidate completion report |
| Performance | Reproducible local estimates for ledger scaling and an isolated state tree experiment | Measure transaction confirmation latency, signature-verification cost, commit size, CPU and memory, and catch-up time on the deployed test workload |

Public testnet readiness also requires a versioned node package, an operator guide, and an independent operator demonstration of startup, sync from genesis, transfer, and verification. Mainnet performance targets require a separate deployment and adversarial-testing plan.
