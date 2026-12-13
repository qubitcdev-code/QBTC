# Native issuance experiment

[Planning limits](mainnet-issuance.md) | [Public proposal](https://github.com/qubitcdev-code/QBTC/issues/164)

**Draft for isolated tests.** The fixed weights, payout cadence and treatment of missed time are experimental. A fresh genesis and separate executable, chain ID, signing domain and database are required. No upgrade, Web import, delegation, slashing or release is authorized.

## Supply

Use checked integer atoms (10^18 per QBTC). Track gross issuance by mining, quiz, PoS, treasury, contributor and reserve, in that order. In whole QBTC their limits are 9,500,000, 500,000, 6,000,000, 2,000,000, 2,000,000 and 1,000,000. Mining includes referral points. Check the two community counters together against 10,000,000 and all counters against 21,000,000. Reserve must remain zero until a separate public protocol upgrade. This leaves at most 20,000,000 available in this experiment.

Charge each positive, uniquely identified genesis output once, even when locked. No unclassified grant. Only protocol rewards can create additional atoms. Transfers and unlocks preserve gross totals. Burn fees once without replenishing any budget. At each commit, sum all outstanding outputs including locks and add cumulative burns. Require equality with gross issuance and the sum of the counters. Reject invalid transitions without mutation. No automatic distributions to other pools.

## Reward transition

Use a whole-second UTC genesis and an exclusive UTC anniversary 100 calendar years later at the same time of day. Clamp February 29 to February 28 when required. Reject unrepresentable dates. Use integer Unix seconds with nanoseconds for ordering. Height one uses genesis time and has no previous votes or reward. Require consecutive heights and strictly increasing timestamps thereafter. Use decided header time only.

Let T be the duration in seconds, G the PoS genesis charge, C the PoS limit, and p and t the previous and current elapsed whole seconds. Evaluate with wide integers before narrowing to checked atoms.

    ceiling(x) = G + floor((C - G) * x / T)
    start = max(p, t - 10)
    delta = ceiling(t) - ceiling(start)

Compute delta only before the deadline. At or beyond it pay zero forever. Same-second blocks pay zero. A two-second gap funds both seconds. A longer outage forfeits all but the latest ten complete seconds. The ten-second bound limits rewards after downtime. It can underpay slow networks. Unfinished time at cutoff and the final second ending exactly at cutoff are forfeited. Never subtract actual issuance from the ceiling to calculate a new payment.

Bind four distinct validator identities to positive fixed voting powers with total W at most CometBFT types.MaxTotalVotingPower and distinct payout owners in trusted genesis. These weights simulate stake without dynamic bonding. For H > 1 use the commit for H-1 embedded in block H, as delivered by DecidedLastCommit. Match all slots to canonical validator order, addresses and powers. Require strictly more than two thirds of total power W committing to the previous block. Check this even when payment is zero. Only Commit earns floor(delta * weight / W). Nil and Absent earn zero. Reject unknown flags. Never redistribute excluded shares or rounding dust. A proposer can omit votes while retaining quorum, so inclusion measures recorded participation only.

Add only positive payouts to gross PoS issuance and spendable outputs after processing ordinary transactions. They first become spendable at H+1. Commit the full timestamp, height, block identity, counters, burns, per-owner cumulative rewards and outputs atomically. Replaying an already committed block must reproduce its saved response without another payment. Bind cached responses to the complete execution request including time, votes and transactions. Reject any conflict at the same height. Authenticate the exact embedded commit and its signatures during independent replay. Recompute block time using the pinned engine version and its configured median-time rule. A separately fetched valid quorum can have different signers and must not replace it.

## Acceptance

- With genesis 2000-02-29 00:00 UTC the deadline is 2100-02-28 00:00 UTC and T is 3,155,673,600. For G = 1 atom, t = 1 and p = 0, delta is 1,901,337,324,620,645 atoms. Three of four equal signers earn 475,334,331,155,161 each. The total paid is 1,426,002,993,465,483. The remaining share and one atom of dust stay unissued.
- For powers 4, 3, 2, 1 in that example and flags Commit, Commit, Nil, Absent, pay 760,534,929,848,258 and 570,401,197,386,193 atoms to the first two. Reject exactly two thirds, missing or duplicate slots, changed powers and an alternative commit substituted during replay.
- Test same-second advances, two-second advances, an eleven-second gap, repeated timestamps, deadline minus one nanosecond, exact cutoff and later blocks. Cover exhausted PoS genesis, one-atom overruns, duplicate grants, locked value, fee burns, invalid transfers, rollback and replay. For G = 1, p = 0 and t = 11 require delta = 19,013,373,246,206,451 atoms. Verify no carry from missed time. Require the sum of cumulative owner rewards to equal gross PoS issuance minus G after every commit. Reject spending a new reward at H and allow it at H+1.
- Before network integration, separately review canonical genesis and wire encodings, payout outpoint derivation, state commitment, storage and proof formats. Verify ordinary nodes reject experimental data. Run four disposable Docker validators and an observer. Compare signed block identity, AppHash, results, all counters, rewards, balances and fees at a common height after downtime and restart. Authenticate signed blocks H and H+1 with full parent linkage. Verify H execution against AppHash and LastResultsHash in H+1. Reject a missing or mismatched successor even when all five endpoints agree. Interrupt execution after FinalizeBlock, after application Commit and before consensus state persistence. Verify exact replay and renewed voting without duplicate payments.
