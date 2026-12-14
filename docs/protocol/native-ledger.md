# QNR1 native reward ledger

[Proposal](https://github.com/qubitcdev-code/QBTC/issues/164) · [Accounting](native-rewards.md) · [Vectors](testdata/native-v1/vectors.json)

This specification applies only to an explicitly selected disposable executable, fresh network and empty dedicated database. No migration, public deployment, Web settlement, claim or release. QNR1 uses the pinned CometBFT v0.40.1 with four fixed ML-DSA-65 validators and an observer without signing power. Use separate ML-DSA-65 keys for consensus and transaction authorization. The trusted operator supplies genesis and the binding of validator keys to payout owners. This experiment does not prove independent operation or post-quantum consensus.

## Encoding and genesis

Concatenate fields in order without padding. Integers u8, u16, u32, u64, i64 and u128 are fixed-width little-endian (signed values use two's complement). Amounts are u128 atoms subject to the accounting limits. All indices start at zero. D(label, bytes) means SHA-256 of ASCII "QBTC/QNR1/" followed by the ASCII label, one zero byte and the supplied bytes. IDs and owners are 32 bytes. Reject noncanonical lengths, extra bytes, overflow and unknown fields. Hex in examples is lowercase display only.

The binary manifest is ASCII QNR1, a fresh 32-byte network nonce, whole UTC genesis Unix seconds i64 (years 1 through 9899, excluding the Go zero instant before engine defaults), exactly four validator records, grant count u32 (1 through 4096) and that many grant records.

- Validator = packed ML-DSA-65 public key (1952), power u64, payout owner. Address = first 20 bytes of SHA-256(public key). Require unique addresses, unique owners, positive powers, total at most types.MaxTotalVotingPower. Sort by decreasing power then increasing raw address. Reject any other order.
- Grant = pool u8, value u128, owner, first spendable height u64. Use pool numbers 0 through 5 in [accounting order](native-rewards.md#supply). Reject reserve, zero value and budget overruns. Height must lie in [1, 2^63-1]. The grant sequence is authoritative. Even equal entries represent separate grants. Include locked value in outstanding supply until spent. No automatic vesting or authorizations outside these fixtures.
- N = D(network, manifest). Chain ID = ASCII qnr1- followed by unpadded base64url of N. Initial height 1. Use types.DefaultConsensusParams() for the pinned version with Validator.PubKeyTypes restricted to ["ml_dsa_65"] and Version.App = 0x514e5231. Derive the genesis document strictly from manifest fields with empty validator names, derived addresses and empty initial engine AppHash. Encode app_state as a JSON string containing the unpadded base64url manifest. Reject duplicate JSON keys or differences from the derived document before applying defaults. Info always reports AppVersion 0x514e5231 and the last committed height and hash (zero height and empty hash before initialization). InitChain must match the document and return the height-zero application hash. Identical retries at height zero return the same response without recharging grants. Block one has no parent ID and commits that height-zero hash and merkle.HashFromByteSlices(nil) for LastResultsHash.

## Outputs and spending

Point = ID followed by output index u32. Coin = value u128, condition byte 1, owner, first spendable height u64. Owner = SHA-256 of ASCII QBTC/OWNER/v1, one zero byte and the packed ML-DSA-65 public key. Synthetic points have index zero. Grant i uses ID D(grant, N || i:u32). A positive payout to canonical validator slot i at H uses ID D(reward, N || H:u64 || i:u8), its bound owner and first spendable height H+1. Never include the current block hash in a point ID.

Body = ASCII QNR1 followed by the exact [v2 body](../../transaction.go) beginning with version 2 as u16, then N, input count u16, points, output count u16 and output records (value u128, condition byte 1, owner). Both counts range from 1 to 16. ID = D(tx, body). Append one packed 1952-byte public key and 3309-byte signature per input in order. Use pure ML-DSA-65 with context QBTC/QNR1 and message D(spend, body || input index u32 || previous coin). Verify owner, N, condition, domain, each witness and every lock. Ordinary v2 and QAL1 must reject these bytes. Reject foreign formats here.

Execute in block order on a copy. Require positive outputs and distinct unspent inputs with first spendable height at most H. Burn input sum minus output sum, requiring at least one atom. New transfer outputs use the body ID and zero-based output position with height H and can be spent by later transactions at H. Reject duplicate IDs even after all outputs are spent. Retain all created IDs including synthetic IDs. Never overwrite a point. Limit raw transaction bytes to 131072 per transaction and 1048576 summed per block, with at most 128 inputs per block. Reject the whole proposal on any invalid operation. A decided invalid block must halt execution without publishing a partial state.

After transfers apply the [reward transition](native-rewards.md#reward-transition) once with this block's fees. Skip zero rewards. Reject unrepresentable heights. Audit every resulting state before publication. Report each successful transaction with an empty ExecTxResult, no synthetic result for rewards, and use state.TxResultsHash in transaction order. No validator or parameter changes.

## Application commitment

AppHash = D(state, the following sequence).

1. N, height u64, decided header hash (32), Unix seconds i64 and nanoseconds u32. Genesis uses height 0, a zero hash and genesis time.
2. Six gross pool counters, global gross, cumulative burns and four cumulative reward totals in validator order, all u128. Genesis rewards exclude grants.
3. Count u64 then all created IDs sorted as unsigned byte strings.
4. Count u64 then each outstanding point and coin ordered by raw ID then numeric index. Include locked outputs. Each outstanding point must reference a retained ID. Keep IDs even after their last output is spent. Reject duplicate IDs, duplicate points and inconsistent counters.

## Replay and acceptance

Cache the exact FinalizeBlock request and response with each committed state. Use the pinned ABCI RequestFinalizeBlock.Marshal() bytes for a fully validated request, with no unknown fields, preserving every ordered vote, evidence item, transaction, hash and timestamp. Compare bytes on retry. An identical request returns the original response without reapplying effects. A conflicting request at that height fails without changing either state. Keep pending effects invisible until a single durable commit of request, response, height, counters, IDs and outputs. Commit retries cannot issue or burn twice. Recover by checking durable state against the trusted genesis and replaying decided blocks from the last consistent checkpoint. Test interruption after FinalizeBlock, after application Commit and before consensus state persistence. At the first interruption application and consensus remain at H-1 and the real application replays H. At the other two the application is at H and consensus at H-1. Before engine replay reconcile the stored application request and response, engine recovery response and decided block H. Reject missing or inconsistent evidence. CometBFT can replay a saved response with a mock application here. Verify real effects do not run twice. Reject corruption or incompatible storage.

Authenticate every full block from genesis through H+1 against the fixed validator set and derived parameters. Verify chain, versions, validator and consensus hashes, transaction and evidence roots, block hash, part set, complete parent BlockID linkage and signed quorum at each height. Check the exact embedded LastCommit against the preceding full ID, including round, slot count, flags, canonical absent slots and all non-absent addresses, timestamps and signatures (including nil). Do not substitute another quorum. Derive DecidedLastCommit using the ordered genesis identities and powers even for absent votes. First height has no parent votes and uses genesis time. Later times strictly increase and must equal state.MedianTime or the accepted state.MedianTimeLegacy fallback for that embedded commit under the pinned engine. Compare every successor's AppHash and LastResultsHash to independent execution of its parent. Missing or mismatched H+1 fails even with five matching reports.

## Reproduction

Use 32-byte seeds with the first byte set and all others zero. Use 11 through 14 for validator keys and 1 through 4 for payout keys assigned after sorting validators. The nonce is SHA-256 of ASCII QNR1 public example. For each positive height H the synthetic header hash is D(fixture, H:u64). Use the first canonical address as proposer, the fixed validator hash, round zero and no evidence. Request fingerprints are SHA-256 of the full marshaled request, for comparison only.

| Height | UTC offset from 2000-02-29 00:00:00 | Expected result |
| --- | --- | --- |
| 0 | 0 | Grant 100 mining atoms to slot 0, available at 1. Grant one security atom to slot 1, locked until 4. Reject an alternative genesis at Unix second -62135596800. |
| 1 | 0 | Transfer 98 atoms to slot 1 and burn 2. The alternate signature using context QBTC/TX/v2 fails on the identical body. |
| 2 | 1 second | No transactions. Slot 3 is absent. Slots 0 through 2 earn 475334331155161 atoms each. Adding the reward spend here fails before reward creation. Replaying the committed request with time advanced one nanosecond conflicts. |
| 3 | 1 second plus 1 nanosecond | All four commit. No new accrual. Spend slot 0's reward to slot 2, burning one more atom. |

Run `go run ./docs/protocol/native-v1 | cmp docs/protocol/testdata/native-v1/vectors.json -` and `go test ./docs/protocol/native-v1`. The fixtures use public deterministic test inputs, synthetic block hashes and assumed authenticated votes. They exercise byte encodings and application transitions only. Full signed proofs, fault injection and the Docker network remain separate acceptance gates.
