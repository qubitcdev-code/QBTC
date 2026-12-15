# QNR2 bounded entitlements (proposal, QIP #190)

Local experiment only. No activation, migration, real payouts or Web settlement.
Use a fresh QNR2 genesis, four immutable equal-power slots in canonical QNR1
validator order and distinct payout owners. Network ID is SHA-256 of ASCII
QBTC/QNR2/network, one zero byte and the exact binary manifest (QNR1 layout
with magic QNR2). Never import a QNR1 database, transaction or balance.

## Transition

Preserve QIP #161 and QNR1 subsidy rules, including the 100-year cutoff,
genesis debits, ten-second cap and authenticated embedded previous commit.
Each positive subsidy increases gross issuance and the slot's cumulative
subsidy immediately. Do not create a reward outpoint or transaction ID.
Use checked integer atoms (18 decimals). For each of four slots persist
subsidy S, redistributed ordinary fees F and gross redeemed watermark R.
All start at zero. F follows the single QNR2 candidate fee experiment
for every QNR2 genesis. Credits never mint. Check sum(F) <= cumulative burns
for the candidate that burns at least half of ordinary fees.

For every block, freeze E = S + F at parent height. Accept at most one
claim per slot. Require signed old = R and old + 1 < target <= E.
Set R to target. Create exactly one ML-DSA-65 output to the configured
owner at index zero, first spendable at H+1, value target - old - 1.
Burn the remaining one atom. This experimental charge is fixed, excluded
from fee redistribution and may leave a final single atom unredeemable.
No expiration of accrued rights. Reject any invalid block atomically.
Charge one input verification and the full wire bytes against block limits.
Reject reused output IDs even after spending. Only after claims and transfers
apply current credits and burns. Independently verify at audit time

    gross = live output value + sum(S + F - R) + burned

Include locked outputs. Never reopen budgets after burns. Reserve stays disabled.
Only unpaid slot state is bounded. Claim outputs, historical IDs and the block
journal can still grow. A validator claiming every block can still create
one output per block. Claim pricing and minimum intervals remain open.

## Wire and acceptance

Body is ASCII QRC2, network ID (32 bytes), slot (one byte 0..3), old and
target (16 bytes each, unsigned little endian). Append a packed ML-DSA-65
public key and signature, with no length fields or trailing bytes. Match
OwnerID to the slot. Sign SHA-256 of ASCII QBTC/QNR2/claim, one zero byte
and body, with context QBTC/QNR2. Output transaction ID uses the same
digest with label claim-id instead of claim. No witness in the ID.

Require deterministic signed vectors, rejection of stale, overlapping,
wrong-network, tampered, unauthorized, too-small and overdrawn claims,
fixed storage across empty reward blocks and exact conservation through
the deadline. Before network acceptance also require atomic crash recovery,
replay, independent reconstruction and signed same-height agreement across
four local validators and a non-signing observer. This component alone
does not authenticate consensus or provide persistence.
