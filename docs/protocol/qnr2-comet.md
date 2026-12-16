# QNR2 local CometBFT adapter

[Issue 195](https://github.com/qubitcdev-code/QBTC/issues/195) |
[Execution](qnr2-execution.md) | [Claims](qnr2-claims.md)

## Isolation and trust

For this experiment start fresh, with the trusted binary QNR2 manifest and
four fixed equal-power validators. Pin the manifest out of band. Set the
chain ID to ASCII `qnr2-` followed by unpadded base64url of the network ID,
initial height one, genesis time from the manifest and app version
`0x514e5232`. Encode the manifest as an unpadded base64url JSON string in
app_state. Use CometBFT default consensus parameters with this app version
and only the ML-DSA-65 validator key type. Require canonical JSON agreement
with the derived document before opening the ledger. Reject mismatched
InitChain inputs. Do not migrate existing databases or activate public rules.

The host verifies signed decisions and embedded commits. ABCI only receives
vote metadata. Require a known proposer, the fixed next validator set hash,
nonnegative round, and the expected ordered previous votes. Height one
uses round zero and no previous votes. Use Commit votes only for fee and
subsidy eligibility. Evidence carries no slashing effect in this experiment.

## Admission and execution

Use the engine mempool. CheckTx evaluates against the next height on the
committed state. PrepareProposal greedily tries candidates in order subject
to both protobuf and ledger budgets. Discard every rejected candidate's
effects. Preserve the shared signature budget and the one-claim-per-slot
limit. Never accrue rewards from local vote hints. ProcessProposal validates
the entire ordered block against the proposed embedded commit without
publishing changes. Reject invalid blocks in full.

FinalizeBlock independently executes the decision. Compute the predicted
AppHash by staging the touched paths in memory against a pinned read-only
snapshot. Verify that the durable update produces the same root. Return
one empty successful ExecTxResult per transaction and no validator
updates. Commit publishes the checked root, ledger edits,
journal row and request fingerprint atomically. Only the committed state is
visible through Info and admission. Record a fingerprint binding the exact
marshaled ABCI request to the local journal row. Historical retries return
the corresponding root and results without advancing the tip. Conflicting
finalizations and uncertain durable writes halt the application until reopen.
Pin the latest journal row by comparing its full contents to the privately
encoded checkpoint row. Never borrow memory from a closed transaction.
On restart replay the journal and check the decision index before handshake.
The index supports local replay and does not replace signed finality evidence.
At height H+1 verify the header's AppHash and LastResultsHash for execution H.

## Acceptance

Exercise genesis substitution, duplicate and invalid transactions, byte limits,
quorum and vote checks, unpublished previews, repeated finalization, historical
replay, restart before and after commit, conflicting requests and damaged
metadata. Retain independent ledger and tree audits off the normal block path.
Before accepting the live experiment run four signing Docker nodes and one
observer on an isolated local bridge for 1,800 seconds with signed transfers,
claims and rotating validator interruptions. Check catch-up and same-height
signed execution, conservation, fees, resource growth and confirmation latency.
No throughput guarantee or public-network readiness follows from a local run.
