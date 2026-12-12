# QIP 144 Fixed-supply assets on a disposable network

**Draft for local experiments.** [Proposal and discussion](https://github.com/qubitcdev-code/QBTC/issues/144). This document defines a separate experiment. Approval permits prototype work only. It authorizes no release, migration, public network or change to the ordinary node.

## Purpose and trust model

Measure issuance and transfer costs while testing whether native fees and asset ownership survive the same failure boundaries. Use the pinned CometBFT engine, four fresh equal-power ML-DSA-65 validators and a non-signing observer. The operator trusts the experimental manifest and controls all five processes. This tests local execution and recovery without establishing independent fault domains or production security.

## Isolation and genesis

Use a separate executable and fresh homes on an isolated Docker network. Require explicit experimental opt-in. When creating a network, require unused validator keys and empty homes. When restarting the same network, preserve each validator's original home, identity and signing state. Never clone an active signer or reset its signing state. Reject ordinary homes, incompatible database schemas, mismatched network identities and inconsistent CometBFT genesis documents before starting a signer. Never import an existing ledger or reuse keys from another network. Preserve ordinary wire v2 behavior and packaging.

The experimental manifest is a JSON object with exactly two members, `experiment` (the literal string `QAL1`) and `base` (a fresh [v2 manifest](devnet-v2.md) validated by `genesis.Parse`). Reject duplicate keys and noncanonicalizable input. Use RFC 8785 canonical bytes of the entire wrapper as CometBFT app state. The base supplies the genesis time, initial height 1, fixed validators, allocations and engine parameters. Keep the embedded base app version at 2. Override only the derived engine app version with 14401. The engine genesis AppHash is empty. Use 14401 for ABCI app version and durable schema. Independently derive and compare the entire engine genesis document on startup. The base network ID and chain ID are never used for execution.

Define `H(tag, bytes)` as SHA-256 of ASCII `QBTC/LAB/`, the literal lowercase ASCII tag, ASCII `/1`, one zero byte and the specified bytes, concatenated without length prefixes. Network ID N is `H(network, canonical wrapper)`. Chain ID is ASCII `qal1-` followed by unpadded base64url of N. All hashes, asset IDs and owner IDs are 32 raw bytes. Integers in custom binary preimages and transactions are unsigned little-endian. CometBFT and RFC 8785 retain their own encodings. An outpoint is a transaction ID followed by a zero-based u32 output index.

The native asset ID is 32 zero bytes. Initialize the native UTXOs from ordered base allocations using `H(genesis, N)` as their common transaction ID and allocation position as index. No issued assets or fees exist at height zero. Every amount uses u128 with the [v2 monetary bound](devnet-v2.md#monetary-amounts), including all intermediate sums. Reject overflow and underflow. JSON amounts are canonical decimal integer strings under v2 rules. Native amounts count QBTC atoms. Each asset counts indivisible units, with no implied exchange rate or decimal metadata.

At startup and InitChain validate chain ID, time, height, validator set, derived consensus parameters, wrapper and stored network identity. On an empty store, atomically persist the complete height-zero state, its AppHash and an independent initialization marker before returning the hash without validator or parameter overrides. Repeated identical InitChain at height zero returns that stored hash. Reject mismatches and any reinitialization at positive height without changing storage. A crash must expose either an uninitialized store or the complete initialized state. Reject partial state. Info reports only durable height and AppHash. Discard uncommitted candidates on restart.

## Wire and authorization

The exact body in order is as follows.

| Field | Bytes | Meaning |
| --- | ---: | --- |
| Magic | 4 | ASCII `QAL1` |
| Network | 32 | N |
| Operation | 1 | 1 issue, 2 transfer |
| Asset | 32 | Zero for issue, existing nonzero ID for transfer |
| Recipient | 32 | Owner of token output 1 |
| Quantity | 16 | Positive issuance supply or transfer amount |
| Fee | 16 | Positive native atoms to burn |
| Native change | 16 | Native input amount minus fee |
| Native input | 36 | One live native outpoint |
| Token input count k | 1 | Zero for issue, 1 through 16 for transfer |
| Token inputs | 36k | Live outpoints in signed order |

Append one packed 1,952-byte ML-DSA-65 public key and one 3,309-byte signature. Require exactly `5447 + 36k` bytes. Reject any other operation, magic, network, count, trailing data or invalid encoding. Use the v2 owner derivation for this public key. The signer must own the native input and every token input. Require distinct outpoints across the whole body. Verify pure ML-DSA-65 over the 32-byte message `H(sign, body)` with ASCII context `QBTC/LAB/1` and no terminator. One signature binds the complete ordered operation. Deterministic signing is required for fixtures only.

The transaction ID is `H(tx, body)` and the transport hash is SHA-256 of the complete wire transaction. Output indices are fixed even when change is absent. Reject collisions with live outpoints before spending. All inputs must resolve against the working state, including earlier transactions in this block. Check the encoded native change exactly. Omit a zero change output. No other output may have zero value.

## Atomic transitions

1. Validate the entire operation before publishing any state. Consume the native input. If native change is positive, create native output 0 for the signer. Increment cumulative native fees by the fee.
2. **Issue** requires the signer as recipient. Compute the new ID as `H(asset, body)`. Reject zero or a previously registered ID. Register the immutable quantity and create token output 1 for the signer. A new valid issuance with another native input defines a separate asset. There is no mint, burn, freeze, symbol registry or administrative transfer.
3. **Transfer** requires all token inputs to carry the named asset. Consume them, create output 1 for the recipient and return the checked input sum minus quantity to the signer at output 2 if positive. A self-transfer follows the same rules.
4. After every transition, native unspent atoms plus burned fees must equal the initial native supply. For each registered asset, unspent units must equal its immutable supply. All non-native outputs must reference registered assets. Reject a failed check without charging a fee or consuming any input. Recipients need a native allocation or native change to pay for subsequent operations. This experiment provides no fee sponsorship or native-only transaction.

## Execution, commitment and recovery

Process transactions in block order. Permit empty blocks. Limit aggregate raw transaction bytes to 1,048,576 and total inputs, including native inputs, to 128 per block. Enforce PrepareProposal's MaxTxBytes using the pinned engine's `types.ComputeProtoSizeForTxs` for the selected transactions. Skipped candidates consume no budget. CheckTx validates against committed state without mutation. PrepareProposal scans candidates in order and skips invalid or over-budget candidates without changing its working state for skipped entries. ProcessProposal rejects the whole proposal on any failure. FinalizeBlock rechecks the exact decided sequence on an isolated working copy, fails closed on invalid blocks and returns the [existing deterministic success results](devnet-v0.1.md) with no validator or parameter updates.

At height h including zero, AppHash is `H(state, encoded state)`. Concatenate these fields in order.

- N, height u64 and cumulative burned atoms u128.
- Asset count u32 followed by all non-native registry records sorted by raw asset ID. Each record is asset ID and fixed supply u128.
- UTXO count u32 followed by all live entries sorted by raw transaction ID then numeric index. Each entry is outpoint, asset ID, owner ID and amount u128.

Reject counts that cannot be encoded. Persist network and schema, genesis supply, registry, UTXOs, cumulative fees, height, AppHash, decided block hash, ordered results and replay identity in one durable transaction before acknowledging Commit. The replay identity is `H(batch, concatenation of u32 length and exact wire bytes for each transaction in block order)`. Replaying the last committed height requires both block hash and replay identity to match and returns the original result without applying changes again. Reject conflicting or noncontiguous replay. Reopen only durable state, validate commitments and supply invariants, and use the pinned engine handshake for recovery. Retain full history.

Use the [devnet finality and result rules](devnet-v0.1.md) with the experimental chain ID, state encoding and transaction IDs. Verify the complete four-slot commit and at least three valid block votes. Verify block linkage and transaction inclusion, replay from trusted genesis and compare execution h with the signed successor's AppHash and LastResultsHash. Never treat admission or an unsigned balance query as finality.

## Conformance and rollout

The `manifest_example` section wraps the repository's `genesis/testdata/devnet-v2.json` as a formatting example only. Check the canonical wrapper digest, network ID and chain ID before exercising fresh experimental genesis. Reject a mutated wrapper under the original identity. Never launch this example.

The [deterministic fixture](testdata/asset-v1/vectors.json) uses a synthetic network of 32 bytes of hex `44` for isolated codec and state tests only. Never accept this shortcut in node genesis. A and B use synthetic 32-byte ML-DSA-65 seeds with first byte 1 and 2 respectively, followed by 31 zero bytes. These public test identities must never hold real funds. Regenerate from the repository root with the pinned Go toolchain.

```sh
go test -count=1 ./docs/protocol/asset-v1
go run ./docs/protocol/asset-v1 | cmp docs/protocol/testdata/asset-v1/vectors.json -
```

| Height | Operation | A units | B units | A atoms | B atoms | Cumulative fee |
| ---: | --- | ---: | ---: | ---: | ---: | ---: |
| 0 | Genesis | 0 | 0 | 100 | 100 | 0 |
| 1 | A issues 1,000 | 1000 | 0 | 90 | 100 | 10 |
| 2 | A transfers 250 to B | 750 | 250 | 88 | 100 | 12 |
| 3 | B transfers 1 to A | 751 | 249 | 88 | 99 | 13 |

Implementation acceptance requires all of the following.

- Reproduce body bytes, transaction and asset IDs, signing digests, deterministic signature hashes, transport hashes and all four AppHashes. Verify both positive and mutated signatures. Test exact funding, omitted output 0, same-block spends, multiple assets, empty blocks, 128 versus 129 inputs and the exact engine proposal size versus a budget one byte short. Test the raw byte counter separately at 1,048,576 and 1,048,577 bytes. The 128-input limit bounds valid raw traffic to at most 128 times 5,447 or 697,216 bytes.
- Reject duplicate issuance replay, repeated or missing inputs, wrong signer or network, unknown or mixed assets, insufficient funds, zero quantity or fee, bad change, malformed wire and arithmetic overflow. Compare pre- and post-rejection state. Test both directions of v2 isolation without writing to the existing network.
- Exercise failures after execution, after durable application commit and before engine state persistence. Prove no double issue, double spend or double burn. Include mismatched replay tests.
- On four disposable local validators and a non-signing observer, repeat the economics with fresh identities. Stop and restart one validator. Reconcile same-height block, AppHash, result hash, supply, ownership, fees and finality across all five endpoints. Record inclusion and confirmation latency, resource use and fee amounts. Preserve reproducible evidence without private material.

The fixed input limits and single-owner rule bound this first experiment. Review findings and their resolution belong on the linked proposal or review PR. Future changes require separate review. Discard experimental state independently. There is no activation height.
