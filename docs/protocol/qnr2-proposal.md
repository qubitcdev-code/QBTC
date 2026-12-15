# Local QNR2 proposal scheduling

[Issue 198](https://github.com/qubitcdev-code/QBTC/issues/198) tests congestion
on disposable local networks. The baseline reached the 128-input block limit.
This experiment changes only how a proposer chooses among available transfers.
FIFO remains the default. Both configurations accept valid proposals in any
order permitted by the existing execution rules. Keep the [QIP 161 issuance
limits](mainnet-issuance.md), [QIP 190 fee split](qnr2-income.md), claim charge,
mempool admission, signing, block limits and commitments unchanged.

## Opt-in rule

Consider at most the first 192 candidates supplied by CometBFT, in order.
Stop before the first claim, complex transaction, malformed or unauthorized
spend, lock violation, repeated input, reused output ID or missing input.
Each eligible transfer must spend one distinct committed outpoint, create
one output and pass the normal QNR2 transfer checks at the proposed height.
Read only the parent state. A child spending a new output therefore ends
the prefix. Derive the fee in integer atoms from the authenticated input
and signed output. These transfers all have the same encoded size.

Use ordinary FIFO selection if the prefix has at most 128 candidates or
a full 128 would exceed either the raw or protobuf byte budget. This keeps
the existing trial overlay for mixed proposals, including ordered chains of
dependent spends. Otherwise take the first 64 in arrival order. Fill the
other 64 from the rest of the eligible prefix by descending fee, breaking
ties by arrival order. The selected independent transfers exhaust the
input budget. Never mutate the supplied transaction order or committed state.

The FIFO share limits priority traffic in each qualifying proposal. It
cannot guarantee a deadline. Each proposer sees its own ordered candidates
and CometBFT may supply a shorter prefix. Measure the extra verification
cost, confirmation latency by fee, backlog and realized throughput against
the same offered workload before considering further use.

## Acceptance

Check both proposal modes against the same signed fixture. Verify the quota,
stable ties, scan bound, exact fees, signature and input checks, byte limits,
dependency fallback, cancellation and repeated calls. Process each mode's
proposal on the other configuration. Compare observed results using the
[concurrent workload](../testing/qnr2-concurrent.md).
