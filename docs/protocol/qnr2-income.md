# QNR2 candidate validator income

[QIP 190](https://github.com/qubitcdev-code/QBTC/issues/190) | [Supply limits](mainnet-issuance.md) | [Subsidy and vote rules](native-rewards.md)

**Local experiment only.** Once issuance ends, a validator needs a source of
income independent of new coins. Test sharing part of existing transfer fees.
This split is provisional. Require a fresh isolated genesis with four equal
powers. Do not reinterpret previous blocks, activate mainnet rules, change Web
settlement or migrate ordinary or QNR1 databases.

## Transition

Sum the fees of successful ordinary transfers in the current block into F in
checked integer atoms (10^18 per QBTC). Exclude failed transactions and claim
charges. Apply the split **once per block**, including after the exclusive
100-year deadline.

- At height one no slot earns fees. Later, authenticate the exact previous
  commit embedded in this block with the same slot order, powers and strict
  quorum checks used for the subsidy. Only Commit is eligible.
- Credit each eligible slot floor(F / 8) in its cumulative entitlement for
  future claims. Burn F minus the sum credited. Burn the full one-atom fee of
  each successful claim separately. Never recycle claim fees into income.
- Count only burns toward cumulative burned value. Neither credits nor
  redemptions affect gross issuance or replenish a budget. Check gross equals
  outstanding UTXOs including locks plus unclaimed value plus cumulative burns.
  Commit all changes atomically and replay without applying any change twice.

A missing signature cannot increase another slot's income. A proposer may
omit a vote while retaining quorum, so recorded eligibility does not prove
all work performed. Self-funded transfers destroy at least half of F. Lifetime
fee credits are bounded by cumulative burns, themselves bounded by gross
issuance. In particular a positive constant fee burn **cannot** continue
forever on a finite supply. At zero demand after expiry there is no new
validator income. No security floor or operating profit is guaranteed.
The fee share, burn fraction and assumptions about demand and costs require
review before any adoption.

## Acceptance and sensitivity model

Run `go test ./internal/qincome ./cmd/qincome` and `go run ./cmd/qincome`.
The latter writes deterministic CSV in atoms. Compare these independent
24-hour samples with one block per second and zero PoS genesis charge.

- Genesis is 2000-02-29 00:00 UTC. Sample the first 86,400 seconds after
  genesis, the last 86,400 seconds strictly before 2100-02-28 00:00 UTC,
  the day starting exactly at that deadline and a day 365 days later.
  Compute each eligible slot's subsidy with both floors applied per block.
- Model 0, 1, 10 and 100 transfers per block at 10^12 atoms each. Compare
  three and four eligible slots, with fixed participation throughout each
  sample. Report per-eligible-slot proceeds after a single subsequent claim
  where possible and compare with hypothetical per-slot daily costs of
  0.01 and 0.1 QBTC. Excluded slots receive zero. Report network transfer
  burns separately from the per-slot claim charge. These are synthetic
  sensitivity cases, not measured throughput or a continuous funding forecast.
- For 15 atoms with three eligible slots expect three credits of one atom
  and a burn of 12. For two transfers paying four atoms each and four signers
  expect four one-atom credits and four burned atoms. Check every slot mask,
  dust, the maximum amount, zero demand, and conservation. At expiry with
  one transfer per second each eligible slot earns 0.0108 QBTC per day before
  the one-atom claim fee, enough only for the lower modeled cost. Verify the
  cutoff and absence of issuance independently of demand.
