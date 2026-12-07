# QBTC Minimal Devnet Protocol

Status: Draft for review

Document revision: 0.3

Wire protocol version: 1

Author and initial maintainer: qubitc_dev (@qubitcdev-code)

## 1. Purpose and scope

This specification defines a local QBTC development network with UTXO transfers, ML-DSA-65 transaction authorization, four equal-weight validators, deterministic execution, and durable recovery.

The milestone uses a fixed validator set. Dynamic staking, validator admission and exit, delegation, rewards, slashing, and production upgrade activation require subsequent specifications. Completion of this milestone establishes a fixed-validator BFT prototype. The long-term project goal remains a Proof of Stake public chain.

MUST, MUST NOT, SHOULD, and MAY express requirements of this draft. Parameter choices remain subject to review. A published fixture identifies a particular devnet instance.

## 2. Implementation profile

The proposed implementation uses Go, CometBFT v0.40.1, and a custom ABCI application. Transaction signatures use the FIPS 204 ML-DSA-65 algorithm through an established implementation such as Cloudflare CIRCL. Exact dependency versions and checksums MUST be pinned before implementation acceptance.

Transaction, consensus, and P2P identity keys have distinct roles. Transaction and consensus keys MUST be generated independently. Consensus sign bytes and signatures MUST follow the pinned engine's implementation. P2P authentication and transport cryptography require a separate assessment.

## 3. Devnet constants

| Parameter | Value |
| --- | --- |
| Wire version | 1 |
| Amount precision | 100,000,000 atomic units per QBTC |
| Amount encoding | uint64 |
| Maximum monetary supply | 2^63 - 1 atomic units |
| Validators | Exactly 4 distinct ML-DSA-65 public keys |
| Voting power | 1 per validator |
| Initial block height | 1 |
| Inputs per transaction | 1 through 16 |
| Outputs per transaction | 1 through 16 |
| Maximum transaction size | 131,072 bytes, including witnesses |
| Maximum raw transaction bytes per block | 1,048,576 bytes |
| Maximum input authorizations per block | 128 |
| Maximum complete block size | 2,097,152 bytes, enforced by the engine |
| Block subsidy | 0 |
| Fee treatment | Burn the input/output difference |
| Minimum fee | 0 |

The monetary bound is a checked arithmetic limit. Each instance's actual supply is the sum of its genesis allocations. The constants define development behavior and remain independent of future mainnet issuance policy.

## 4. Primitive encodings

All integer fields use unsigned, fixed-width, little-endian encoding. Hashes are raw 32-byte values. Array indices start at zero. `||` denotes byte concatenation. A tag written with `\0` terminates with exactly one zero byte.

Lengths count bytes. A decoder MUST reject unsupported versions, unknown condition types, invalid counts, truncation, oversized payloads, and trailing bytes before invoking expensive cryptography. Binary consensus data MUST NOT depend on JSON object order or native-language structure layout.

JSON is used for genesis configuration and diagnostic output. Diagnostic hashes use lowercase hexadecimal. Atomic amounts in diagnostic JSON use decimal strings to preserve precision.

## 5. Genesis and network identity

Each instance has a genesis manifest with exactly these fields:

| Field | Representation and constraints |
| --- | --- |
| `protocol_version` | Integer 1 |
| `genesis_time` | UTC text in `YYYY-MM-DDTHH:MM:SSZ` format, representing a valid instant |
| `initial_height` | Integer 1 |
| `validators` | Four objects with `public_key` and `power` |
| `allocations` | 1 through 65,535 objects with `amount`, `condition_type`, and `owner_id` |
| `consensus_params` | Complete consensus-parameter object for the pinned engine profile |

Validator `public_key` values are lowercase hexadecimal encodings of 1,952-byte packed ML-DSA-65 keys. `power` is integer 1. Validators MUST be sorted by public-key bytes and MUST have distinct public keys and distinct engine-derived addresses. Engine APIs may reorder this set according to their own rules without changing membership or power.

Allocation `amount` values are positive decimal strings without leading zeros and within the monetary bound. `condition_type` is integer 1. `owner_id` is exactly 64 lowercase hexadecimal characters. Allocation order is significant and determines genesis output indices. Repeated owners are allowed. The checked allocation sum MUST satisfy the monetary bound.

The manifest MUST reject duplicate JSON properties, unknown fields, and invalid encodings. Its canonical bytes are produced using RFC 8785 JSON Canonicalization Scheme (JCS). The accepted manifest is restricted to values supported by JCS. Large monetary values are strings as specified above.

```text
network_id = SHA256("QBTC/NETWORK/v1\0" || JCS(manifest))
chain_id   = "qbtc-" || base64url_without_padding(network_id)
```

The derived chain ID is 48 ASCII characters. This binds both application transactions and engine consensus signatures to the same manifest without a self-referential hash. The manifest MUST NOT contain either derived identifier.

The engine genesis file MUST contain the derived chain ID, the manifest's time and initial height, the same validator set, and the exact consensus parameters represented by the manifest. Its application state carries the manifest. Startup and `InitChain` MUST validate these relationships and any stored network identity.

The consensus profile MUST allow only `ml_dsa_65` validator keys, disable vote extensions, set `version.app` to 1, enforce the complete-block byte limit, and retain all blocks for the acceptance tests. Other engine consensus parameters MUST be explicit in the checked-in profile fixture and reviewed before the implementation milestone is accepted. Unknown or unsupported profile fields MUST fail initialization.

Genesis outputs use the following outpoints:

```text
genesis_tx_id = SHA256("QBTC/GENESIS/v1\0" || network_id)
outpoint     = (genesis_tx_id, allocation_index)
```

Changing the manifest creates a different network and requires fresh chain data. There is no runtime issuance transaction in this version.

### 5.1 Initialization and height-zero recovery

On an empty application database, `InitChain` MUST validate the request and atomically persist the complete initial UTXO set, genesis supply, zero burned fees, execution height 0, network identity, initial application hash, and an initialization marker. The marker MUST be written in the same database transaction as the initial state. The response MUST follow durable persistence and return the initial application hash, with no validator or consensus-parameter overrides.

At height 0, a repeated `InitChain` for the same validated manifest MUST return the stored initial hash without changing allocations, supply, or any state. A different network identity or inconsistent request MUST fail without modifying the database. An `InitChain` request after a positive execution height MUST fail without resetting the ledger.

After a crash during initialization, database recovery MUST expose either the complete initialized state or an empty uninitialized state. A partially initialized database MUST NOT be used for consensus. `Info` MUST report only the durable application height and hash, and `AppVersion` MUST be 1. Because the engine may repeat `InitChain` when the reported height is 0, the initialization marker MUST be independent of block height.

## 6. Transaction wire format

Each engine transaction contains exactly one QBTC transaction. Its bytes are `body || witnesses`.

### 6.1 Body

| Field | Encoding |
| --- | --- |
| `version` | uint16, value 1 |
| `network_id` | 32 bytes |
| `input_count` | uint16 |
| `inputs` | `input_count` consecutive input records |
| `output_count` | uint16 |
| `outputs` | `output_count` consecutive output records |

An input record is a 32-byte previous transaction ID followed by a uint32 output index. An output record is a uint64 amount, a uint8 condition type, and a 32-byte owner ID. Input and output order is significant. An output has an implicit outpoint formed from its transaction ID and position.

For condition type 1:

```text
owner_id = SHA256("QBTC/OWNER/v1\0" || packed_public_key)
```

The complete body length is `38 + 36 * input_count + 41 * output_count` bytes.

### 6.2 Witnesses

Each input has exactly one witness in the same order. A witness is a 1,952-byte packed public key followed by a 3,309-byte signature. There is no additional witness count or per-witness length field in wire version 1.

The exact transaction length is:

```text
38 + 5297 * input_count + 41 * output_count
```

A transaction with one input and two outputs is 5,417 bytes. A transaction with 16 inputs and 16 outputs is 85,446 bytes. Both fit the transaction byte limit. Every transaction must independently satisfy both count and byte limits.

### 6.3 Transaction identifiers

```text
tx_id        = SHA256("QBTC/TXID/v1\0" || body)
transport_id = SHA256(body || witnesses)
```

`tx_id` identifies QBTC outputs. `transport_id` identifies exact broadcast bytes using the engine's transaction-hash convention, which MUST be checked against the pinned implementation. RPC output MUST label both explicitly. Distinct valid witnesses may share a `tx_id` while having different `transport_id` values.

## 7. Authorization

For input index `i`, obtain its referenced output from the current execution view and construct:

```text
spend_message = "QBTC/SPEND/v1\0" || body || uint32_le(i) || encoded_previous_output
context       = ASCII("QBTC/TX/v1")
signature     = ML-DSA-65.Sign(secret_key, spend_message, context)
```

Use the standard FIPS 204 external pure ML-DSA interface directly over `spend_message`. This draft removes the earlier application-level SHA-256 prehash from authorization. Internal signing functions and HashML-DSA are incompatible with this specified interface.

The verifier MUST validate the packed public key, match its owner ID to the referenced output, and verify the signature using the exact context. Valid deterministic and randomized signatures are accepted. Reproducible test vectors use deterministic signing. Production-quality key generation MUST use operating-system cryptographic randomness.

This construction binds authorization to the network, complete transaction body, input position, and referenced output. Consensus signing retains the engine's separate sign-byte construction and context handling.

## 8. Transaction validity and execution

Validation MUST use the ordered block execution view. Each transaction MUST satisfy the encoding and resource limits, reference this network, use distinct inputs, and provide valid authorization for every existing input. Every output amount MUST be positive. All intermediate monetary additions and subtractions MUST be checked.

```text
fee = sum(input amounts) - sum(output amounts)
```

The input sum MUST be at least the output sum. The transaction's input sum, output sum, and resulting burned-fee total MUST remain within the monetary bound.

A valid transaction consumes all inputs, creates all outputs, and adds the fee to cumulative burned fees as one state transition. The application MUST reject duplicate `tx_id` values within a proposed block and creation of any already-existing outpoint. Invalid transactions MUST produce no ledger changes.

Transactions execute in block order. An output created earlier in a block MAY be spent later in the same block. Reverse dependencies and conflicting spends invalidate the proposal. The first local mempool profile admits transactions against committed UTXOs, so ordinary submission of a child may require its parent to commit first. Proposal validation MUST still implement the ordered execution rule independently of the mempool.

For every committed state:

```text
sum(unspent output amounts) + burned_fees = genesis_supply
```

There are no additional issuance, reward, administrative transfer, or recovery transaction types in wire version 1.

## 9. Block processing and persistence

Use one shared transaction-validation and state-transition implementation across proposal preparation, proposal validation, execution, and replay. Proposal evaluation uses isolated candidate state. Abandoned or rejected candidates MUST leave committed state intact.

The proposer MUST filter invalid or conflicting transactions and honor both application resource limits and the engine-provided transaction budget. Every validator MUST evaluate the received order and reject the entire proposal if any transaction is invalid. Empty blocks are valid and SHOULD continue to be produced during the test profile.

After a block is decided, deterministic execution produces the state for height H. A decided block inconsistent with validation rules is a fatal implementation fault. The node MUST halt with diagnostics rather than silently omit transactions. Such a halt provides no automatic rollback of consensus finality.

At application commit, persist UTXOs, burned fees, execution height, network identity, decided block hash, application hash, and the execution results needed to reproduce the last finalized response atomically. The acknowledgment MUST follow durable persistence. Startup reports only durable application state. Replay of an already-durable height MUST match the recorded block hash, return the recorded deterministic result, and MUST NOT apply transfers twice. Noncontiguous or conflicting replay MUST fail safely.

The adapter MUST follow the pinned engine's recovery handshake, including crashes between the engine's decision, application execution, durable application commit, and engine-state update. Application execution MUST return no validator-set or consensus-parameter updates in this version. This milestone retains block history and uses block replay for catch-up. Snapshot restoration requires a later specification.

### 9.1 ABCI transaction results

`FinalizeBlock` MUST return exactly one non-nil transaction result per input transaction, preserving block order. Since proposal validation requires every transaction to be valid, every result in a conforming block has the following values:

| Result field | Required value |
| --- | --- |
| `Code` | 0 |
| `Data` | Empty byte string |
| `GasWanted` | 0 |
| `GasUsed` | 0 |
| `Log`, `Info`, `Codespace` | Empty strings |
| `Events` | Empty list |

The first four fields determine the engine's transaction-results commitment. Fees remain governed by the monetary rule and do not change these gas fields. The result list for an empty block is empty. Compute `results_hash_H` using the pinned engine's `state.TxResultsHash` over this ordered list, including its empty-list behavior, without implementing an alternate serialization or Merkle algorithm.

The adapter MUST persist or reproducibly recover the specified result list with the committed state. Re-execution and idempotent recovery MUST produce the same `results_hash_H`. The header at H+1 MUST contain this value in `LastResultsHash`. Result-count mismatches and deviations from the required result fields MUST fail adapter conformance tests, even if the application hash matches.

## 10. Application state commitment

At execution height H:

```text
state_hash_H = SHA256(
    "QBTC/STATE/v1\0"
    || network_id
    || uint64_le(H)
    || uint64_le(burned_fees)
    || uint64_le(utxo_count)
    || sorted_utxo_records
)
```

Each record is the 36-byte outpoint followed by the 41-byte output. Sort records by transaction-ID bytes and then by numeric output index. The initial state has H = 0 and burned fees = 0. Subsequent heights MUST be consecutive and representable by the engine's signed height type.

Database iteration order MUST NOT affect this commitment. Local time, randomness, logs, and external services MUST NOT influence deterministic state. This whole-state digest is suitable for the small devnet. Efficient state proofs and scalable state trees require a later design.

The adapter returns `state_hash_H` as the execution result AppHash for H. Under the proposed engine profile, the header at H+1 commits to that application hash. Queries and reports MUST label application execution height explicitly to avoid confusing it with header height.

## 11. Finality and operational assumptions

The validator set is fixed at genesis, with total voting power 4. Finality requires strictly more than two thirds of total power, or at least 3 distinct valid signers. Honest validators follow the engine's locking and signing rules. BFT safety assumes less than one third Byzantine voting power. Liveness additionally needs sufficient responsive voting power and eventual network synchrony.

### 11.1 Commit representation and verification

Use the pinned engine's `types.Commit` format with exactly four signature slots in the genesis-derived engine validator-set order. Three block signatures and one absent slot can form a valid commit. A compact list containing only three signature slots is invalid. The absent slot MUST satisfy the engine's `BlockIDFlagAbsent` encoding, including its empty address, timestamp, and signature requirements. A `BlockIDFlagNil` entry represents a signed nil vote and contributes no voting power to the block.

The verifier MUST validate the header and `Commit.ValidateBasic()`, require the genesis-derived chain ID and intended height, and require the engine-computed header hash to equal `commit.BlockID.Hash`. It MUST call `ValidatorSet.VerifyCommit(chain_id, full_block_id, height, commit)` with the trusted fixed validator set and the full block ID bound to the signed commit. If the full block is supplied, its engine-computed full block ID MUST match as well.

Full verification checks every non-absent signature, including signed nil votes, and requires at least three valid block votes. Three valid block votes plus a malformed or invalid fourth non-absent vote MUST be rejected. Duplicate signers, incorrect slot addresses, negative heights or rounds, invalid flags, and mismatched block IDs MUST be rejected. `VerifyCommitLight` and other early-exit or fractional-trust helpers MUST NOT be substituted in the devnet verifier. The engine header hashes, validator-set ordering, and full block-ID encoding MUST NOT be replaced with QBTC-specific approximations.

### 11.2 Transaction and state evidence

A receipt MUST distinguish local admission, block inclusion, local durable execution, and independently verified state. For inclusion at height H, the verifier MUST recompute both transaction identifiers from the exact broadcast bytes, verify inclusion of that exact transaction with the engine's transaction-proof verifier against the authenticated header's `DataHash`, and verify the commit for that header using section 11.1. A transaction-pool acknowledgment or a commit for a different block does not confirm the transaction.

State verification MUST use either authenticated deterministic replay from trusted state through H or all of the following whole-state checks:

1. Verify the H+1 header and commit against the same trusted network and validator set. Require `header_H_plus_1.LastBlockID` to equal the full verified block ID at H.
2. Obtain the complete state snapshot at execution height H, containing the network identity, height, burned fees, and all UTXO records. It is a verification artifact and MUST NOT be installed through a snapshot-sync interface in this milestone.
3. Reject duplicate outpoints, malformed records, invalid amounts or conditions, incorrect network or height, and any monetary-invariant failure. Encode and hash the entire snapshot using section 10. The computed hash MUST equal the authenticated H+1 `AppHash`.
4. Only after authentication, evaluate the claimed UTXO presence, absence, owner, amount, or balance against that snapshot. For transfer acceptance tests, use controlled transactions with known expected postconditions and no subsequent spends of the target outputs before H.

For the replay path, verify block linkage and commits and execute the protocol from the trusted starting state. For either path, the verifier MUST check that H+1 `LastResultsHash` equals the result commitment specified in section 9.1 before treating execution evidence as conforming. A signed digest alone MUST NOT authenticate a separately supplied RPC balance. The first block's execution result is anchored by the second block's header under these same rules.

Validator signing state MUST survive restarts. The same consensus key MUST NOT operate in two live signer processes. A restart test retains signing state. Restoring an older signer-state backup while reusing the key is unsafe.

The security model depends on the selected hash functions as well as ML-DSA-65. Selecting a category-3 signature scheme does not establish category-3 security for all commitments, identifiers, or engine internals. Review engine address derivation, signer storage, transport authentication, and denial-of-service behavior before making broader post-quantum security claims.

## 12. Conformance and remaining gates

The [acceptance plan](../testing/devnet-acceptance-v0.1.md) defines required evidence and scenarios.

This document is ready for design review. Implementation acceptance also requires the exact engine consensus-profile fixture, canonical genesis fixture, pinned dependencies, deterministic hexadecimal transaction/signature/state vectors, and passing integration results. Those artifacts are pending and MUST NOT be described as verified.

The protocol review must explicitly approve precision, monetary bounds, fee burning, capacity limits, and the fixed-validator milestone. Separate specifications cover staking economics, mainnet allocations, Merkle-based spending conditions, wallet backup/recovery, production signer infrastructure, transport cryptography, and upgrade activation.

## References

- [NIST FIPS 204](https://csrc.nist.gov/pubs/fips/204/final) defines ML-DSA. ML-DSA-65 uses 1,952-byte public keys and 3,309-byte signatures.
- [CIRCL ML-DSA-65](https://pkg.go.dev/github.com/cloudflare/circl/sign/mldsa/mldsa65) exposes signing and verification with a context string.
- [CometBFT ML-DSA-65](https://pkg.go.dev/github.com/cometbft/cometbft/crypto/mldsa65) documents the engine's separate consensus-key implementation.
- [CometBFT ABCI methods](https://github.com/cometbft/cometbft/blob/v0.40.1/spec/abci/abci%2B%2B_methods.md) describe proposal handling, application execution, commit persistence, startup reporting, and next-header AppHash placement.
- [CometBFT consensus](https://github.com/cometbft/cometbft/blob/v0.40.1/spec/consensus/consensus.md) defines the engine's consensus rounds and voting thresholds.
- [RFC 8785](https://www.rfc-editor.org/rfc/rfc8785) defines JCS canonicalization used for manifest identity.
