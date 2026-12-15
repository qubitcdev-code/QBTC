# QNR2 local ledger execution (QIP #190)

Use the single QNR2 claim, income, transfer and tree proposals together.
Only run with a new isolated database. The host authenticates ordered blocks,
their time, hash and previous commit against the pinned genesis. Reuse the
QNR1 manifest layout with QNR2 magic, four equal powers and QNR2 domains.
The tree root is the application hash. All integers below are little endian.

- Key C || txid || uint32(index) stores a transfer coin.
- Key I || txid stores byte 1 forever, including spent and genesis IDs.
- Key H stores network ID, uint64 height, block hash, int64 Unix seconds,
  uint32 nanoseconds, six pool totals in issuance order, gross, burned,
  four subsidies, four fee credits, four redeemed amounts and live value.
  Amounts occupy 16 bytes. At genesis the block hash is zero.

Execute in wire order with an overlay on authenticated point reads. Never
scan for normal execution. Apply parent-based claims, aggregate successful
transfer fees, credit eligible slots and advance issuance with only burned
fees. Update live value on spends and creations. Check conservation before
publishing. Atomically commit the final writes with a journal entry per
height. Rebuild issuance from genesis on recovery, verify each recorded
root and compare the reconstructed state with independent tree and coin
audits. Journal storage and startup replay scale with history.

Acceptance requires identical roots after restart, failed block rollback,
claim maturity and replay checks, no coin or ID growth on empty blocks,
ordinary fee rounding and deadline checks. Before accepting the experiment,
compare signed roots on four Docker validators and an observer, including
interrupted writes. No existing application imports this experiment.
