# QNR2 signed execution verification

[Issue 195](https://github.com/qubitcdev-code/QBTC/issues/195) covers a
disposable local CometBFT network. The earlier synthetic signing fixture
is not a source of live finality. Pin the QNR2 genesis document outside
the RPC path. Use the four genesis ML-DSA-65 keys in canonical address
order, with fixed equal positive voting powers. Do not import older histories.

## Verification order

Begin at height one with the trusted genesis and no previous block. For
each consecutive height require the complete block and a commit for its
full ID, including the part set header recomputed from the body. Require
the pinned chain ID, application and consensus versions, validator set,
consensus parameters and a known proposer. Use CometBFT validation for
the initial time and subsequent weighted median times. Evidence receives
CometBFT basic format and size checks here. The engine handles evidence
pool validation. There is no slashing or validator change in this experiment.

Verify all four decision slots, including every signed nil vote. Signed
addresses must match the respective slots. Require canonical absence and
strictly more than two thirds of voting power for the block. Height one
has an empty, zero-valued last commit. At later heights recompute the
previous verified block's full ID, match the header link, and validate
the embedded last commit independently against that ID. Use only this
embedded participation for rewards and fee credits. Another valid RPC
commit can contain a different subset of votes.

The block verifier returns execution inputs. Before accepting the block
the replay caller must compare its AppHash and LastResultsHash with the
previous independently derived root and ordered ABCI result hash. Begin
with the root after InitChain and the empty result commitment. Execute
the returned inputs in order. A report through height H requires the
signed successor at H + 1. Compare the same execution height on all
replicas. Neither an unsigned tip nor a block identifier alone attests
the resulting ledger.

## Acceptance

Exercise the initial block, a valid successor with a different decision
subset, a signed nil vote and an absent slot. Reject malformed signatures,
wrong addresses, insufficient quorum, modified block bytes, invalid
parent links, wrong time and inconsistent embedded commits even if the
successor has its own valid signatures. Reject missing or unexpected
parents. Separately replay signed results and audit all monetary
invariants in the local integration exercise.
