# QIP 161: QBTC mainnet issuance and allocation

[Public discussion](https://github.com/qubitcdev-code/QBTC/issues/161) | [Governance](../../GOVERNANCE.md)

**Status.** Planning baseline for a Proof of Stake mainnet. Merging this document does not create coins, grant claims, migrate balances or activate any consensus rule. The [wire v2 devnet](devnet-v2.md) and [QAL1 experiment](asset-experiment.md) retain their own genesis allocations and accounting.

## Issuance limits

The [allocation table](../../README.md#planned-mainnet-supply) sets five lifetime budgets. Together they cap gross issuance at 21,000,000 QBTC, or `21000000000000000000000000` atoms at 18 decimal places. The issuance window starts at mainnet genesis and lasts 100 years. The cap is a maximum. Actual issuance can be lower.

Charge each newly created atom exactly once to one category and once to the global total, including genesis grants and locked outputs. A community issuance also consumes its corresponding sublimit. Transfers and unlocks of previously issued funds do not consume the budget again. No burn restores issuance capacity. The 1,000,000 QBTC reserve remains unissued unless a public protocol upgrade enables it within the original cap and window.

Use integer atoms for accounting. Check all intermediate arithmetic. Display percentages are rounded independently and must never drive allocation.

## Community airdrop

| Pool | Lifetime budget (QBTC) | Share of community budget | Initial daily Web budget (QBTC) |
| --- | ---: | ---: | ---: |
| Mining, including eligible referral points | 9,500,000 | 95% | 3,000 |
| Quizzes | 500,000 | 5% | 100 |
| Total | 10,000,000 | 100% | 3,100 |

Under the current Web rules, eligible referral points participate in mining. There is no separate new referral pool or daily points cap. Points determine relative shares within a funded pool. They do not increase the budget.

For each pool, let `n` be the number of complete 30-day periods since the original campaign start. The daily budget in atoms is `floor(base_atoms * 99^n / 100^n)`. Apply the floor separately to each pool using its original base. Settlement follows the 00:00 UTC activity boundary. Do not restart the campaign clock at mainnet genesis.

### Reconciliation example

Ignoring rounding, extending this formula indefinitely gives 9,000,000 QBTC for mining and 300,000 QBTC for quizzes. The theoretical differences from the two budgets are 500,000 and 200,000 QBTC. These figures do not measure outstanding claims or establish an extra reserve.

For a reproducible finite illustration, assume 36,525 campaign days under the current rules, full distribution every day and no historical adjustments. The following Python 3 calculation checks the two sublimits and the global allocation sum.

```python
unit = 10**18
days = 36_525
budgets = (9_500_000, 500_000)
assert sum(budgets) == 10_000_000
assert sum(budgets) + 6_000_000 + 2_000_000 + 2_000_000 + 1_000_000 == 21_000_000

def distributed(base):
    total = 0
    for n, start in enumerate(range(0, days, 30)):
        daily = base * unit * 99**n // 100**n
        total += min(30, days - start) * daily
    return total

paid = [distributed(base) for base in (3_000, 100)]
assert all(amount <= cap * unit for amount, cap in zip(paid, budgets))
remaining = sum(budgets) * unit - sum(paid)
assert remaining == 700_045_116754878701049910
```

That scenario leaves 700,045.116754878701049910 QBTC unissued. The Web campaign and the mainnet issuance window may start on different dates. Actual reconciliation needs the original start date, settlement history, legacy rules, precision transitions, undistributed amounts and the mapping cutoff.

## Candidate operating rules for public review

These choices require further specification and approval before activation.

- **Unallocated funds and fees.** Leave unused mining and quiz budgets in their original pools. Do not automatically redistribute them or mint a catch-up payment. Burn transaction fees. End all new issuance at the deadline, including claims that would require minting.
- **Deadline.** Use the UTC calendar anniversary, with February 28 for a February 29 origin when the target year is not a leap year. Include genesis and exclude the deadline. Specify the consensus time source and the handling of a partial final epoch before activation.
- **PoS security rewards.** For category cap C, genesis charge G, elapsed seconds t and window length T, use a cumulative ceiling of `G + floor((C - G) * min(t, T) / T)` for nonnegative t. With no genesis charge the budget averages 60,000 QBTC per year. Allocate only each epoch's increase by active stake and verified participation. Leave unearned amounts unissued. Specify eligibility, epoch boundaries, delegation, rounding and penalties separately.
- **Core contributors.** Consider 48 months of vesting from genesis with a 12-month cliff. Unlock nothing before month 12, then 12/48 at month 12. At completed month m thereafter use `floor(grant_atoms * min(m, 48) / 48)` as the cumulative unlocked amount. Publish grant totals, custody rules and calendar conventions before funding.
- **Treasury.** Require a public budget decision for each tranche. Do not automatically mint treasury or contributor funds.
- **Historical claims.** Reconcile finalized entitlements by account, original activity date and pool in atoms. Preserve historical date keys. Classify legacy standalone referral awards explicitly before migration. Freeze a snapshot and publish totals and a commitment without personal data. Require proof of account ownership, a signed destination binding and proof of a stable entitlement ID. Reject duplicate claims across snapshot revisions. For each entitlement, either pay from previously charged escrow or charge the budget and mint on claim. Commit the claim record and accounting changes atomically. Track post-snapshot accruals separately. Conversion rate, cutoff, disputes and expiry remain open.

A claim proof establishes inclusion in a snapshot. It cannot establish that the Web records were complete or correctly settled. Before accepting a snapshot, specify who prepares it, who independently reconciles it against settlement records and who authorizes its commitment after disputes are resolved.

## Acceptance before activation

1. Check all five category totals and both community sublimits at genesis and after each issuance. Reject a one-atom overrun at every limit without mutating state.
2. Test the deadline on both sides, leap dates, partial epochs, inactivity, cliff boundaries and final vesting dust. Verify that burns never increase available issuance.
3. Reconcile issued atoms with outstanding outputs and cumulative burns. Test legacy precision, duplicate claims, snapshot revisions, escrow transfers and interrupted commits.
4. Verify identical issuance counters, claim status, balances and commitments at a common signed height after restart and replay. Document the activation process separately before any network change.
