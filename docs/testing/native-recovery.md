# Local QNR1 application recovery

Run from the repository root with the Go version in go.mod.

```sh
go run ./docs/protocol/native-v1 | cmp docs/protocol/testdata/native-v1/vectors.json -
go test -race -count=1 -v -run '^(TestStore|TestHistoricalResponse$)' ./internal/nativelab
```

Each process-death case creates an isolated temporary database, initializes the
[example history](../protocol/native-ledger.md#reproduction) and launches a
child test binary. The child executes a block, checks the request fingerprint,
AppHash and ordered results, and sends SIGKILL to itself at the selected point.
A timeout or ordinary exit fails the test.

| Interrupted operation | After execution, before commit | After commit |
| --- | --- | --- |
| Height 2 reward creation | Reopen at 1 | Reopen at 2 |
| Height 3 reward spend | Reopen at 2 | Reopen at 3 |

The parent checks every outstanding output, issuance counter, cumulative
payout and burned fee against independent execution from genesis. It then
resubmits the interrupted request and finishes at height 3. Expect three
burned atoms and reward totals of 475334331155161 atoms for each of the
first three validators and zero for the absent validator.

The local bbolt database stores a manifest-bound checkpoint and a contiguous
journal. A single write transaction appends a length-prefixed request and
its response and replaces the full state checkpoint, including a running
digest of the records. On reopen, re-execute from the trusted manifest and
compare the canonical records and final checkpoint byte for byte. A failed
write stops further use until reopen. The journal retains all heights.
Restart cost grows with history and state size.

These tests assume authenticated inputs. Local checksums cannot detect the
replacement of a whole history by another internally consistent history.
Compare to signed blocks before trusting recovered state. This exercise
does not test CometBFT state writes, storage hardware failure or a live network.

## ABCI and signed execution

Run the native application and engine checks with the race detector.

```sh
go test -race -count=1 -v -run '^(TestEngineBinding|TestNativeABCIHistory|TestConflictingDecisionHalts|TestSignedExecutor)$' ./internal/nativelab
```

The first three tests cover genesis validation, version negotiation, admission,
proposal selection, conflicting decisions, request fingerprints and durable
replay of the published synthetic vectors. The adapter accepts only the
derived engine profile. Operators must separately agree on a trusted manifest.

TestSignedExecutor builds four blocks using the pinned CometBFT block executor
and the public example keys. Three validators sign the first block. Their
votes appear in the second block and create three rewards. The third block
spends one reward. The fourth authenticates the third block's application
hash and ordered results. The application is closed and reopened between
blocks. Each signed block has a real header hash in place of the synthetic
fixture hash, so compare effects and successor commitments, not the two
sets of AppHash strings.

This test constructs votes locally with public test seeds. It uses in-memory
engine databases, a temporary application database, no network listeners
and no autonomous consensus rounds. It does not establish network liveness,
independent participation, engine crash recovery or Docker acceptance.

## Signed engine recovery

Run `go test -race -count=1 -v -run '^TestNativeEngineRecovery$' ./internal/nativelab`.
Each case uses fresh temporary databases. At height 2 (reward creation)
and height 3 (reward spending), the child sends itself SIGKILL after FinalizeBlock,
after application Commit, or just before the engine state batch is written.
The parent checks the signed block and interrupted request, then runs the
CometBFT handshake. Only the first cut should re-execute the application.
The other cuts require a matching saved response. The test checks the
recovered commitments and advances through height 4 to verify rewards and fees.

Before handshake, Application.CheckInterruptedBlock verifies the single
outstanding decision against the fixed validator set. It checks the initial
height, full consensus parameters, historical validator index and the block
ID in the metadata that handshake will use. Each cut exercises a changed
initial height, changed vote extension settings, altered part set hash and
missing validator index. For a durable application
commit it reconstructs the request and checks both saved engine responses
against the reopened journal. The test deletes and changes each response in
the temporary engine database and requires rejection before handshake.
It restores the original bytes before allowing recovery.

A separate uninterrupted run supplies the expected request, response,
consensus state, complete checkpoint, outstanding outputs, created IDs and
accounting totals. The test uses deterministic signatures and compares the
same signed history through height 4. The ledger CI race suite runs this test.

The offline check assumes an initialized application, one outstanding block,
retained responses and exclusive access. Live startup integration and Docker
validator and observer recovery remain separate checks. No production crash
controls are introduced.

## Signed supply audit

Run the offline verifier tests with the race detector.

```sh
go test -race -count=1 -v -run '^(TestSignedSupplyAudit|TestSignedWrongSuccessor|TestAuditRejectsIncompleteHistory)$' ./internal/nativelab
```

Replay starts from the trusted binary manifest and uses the native state
transition without opening the replica journal. It checks the signed block,
full parent ID, embedded votes, time and ordered results at each step.
A report at H requires a signed block H+1. Its balances include locked coins.
All amounts are strings of atoms, with 10^18 atoms per QBTC. The six issued
amounts cover mining, quizzes, validator security, treasury, contributors
and the inactive reserve. Rewards use the original validator slot order.

At height 3 the signed fixture has 1426002993465584 atoms of gross issuance,
1426002993465581 outstanding and 3 burned. The first three validators each
earned 475334331155161 atoms. The fourth earned zero. Adding its valid vote
to the separate RPC commit leaves the signed history and report unchanged.
The tests round-trip CometBFT JSON and exercise a noncanonical latest commit.
They reject inconsistent signed successors and incomplete responses.
Live RPC collection and cross-replica comparison require a separate run.

## Live validator commit recovery (#188)

Run on a machine with ten available loopback ports. The tagged suite uses
six independent fixtures. Each has four equal validators and one non-signing
observer. No public service, existing home or external operator is needed.

```sh
go vet -tags=devnet_integration ./cmd/qbtc-nativelab
go test -race -tags=devnet_integration -run '^(TestNativeLiveRecovery|TestNativeCrashTargetCountsCommittedPayments)$' -count=1 -timeout=10m -v ./cmd/qbtc-nativelab
```

Each row is exercised once on the first payment (spending the genesis grant)
and once on the second payment (spending validator rewards). H is the signed
height containing the selected transaction.

| SIGKILL boundary | Block store | Consensus state | Application | Saved ABCI response |
| --- | --- | --- | --- | --- |
| After FinalizeBlock, before it returns | H | H-1 | H-1 | H-1 |
| After application Commit, before it returns | H | H-1 | H | H |
| Before the matching state batch WriteSync | H | H-1 | H | H |

Only the tagged test executable can pause at a boundary. It starts validator
3 from genesis. Before sending funds, confirm its participation in a signed
commit and sufficient earnings for the reward payment. The parent checks the child PID, boundary, height and
transaction hash, sends SIGKILL and requires signal termination. A normal
exit or timeout fails the case. The other three validators and observer
supply a signed history through H+1. The parent inspects copies of the
stopped databases and checks the exact transaction, signed parent and
decision, saved results, AppHash and durable heights. Repeating the decided
request twice on the copy must produce the same commitments. Only the first
row permits the application to advance on the first replay.

Restart uses the ordinary binary and original home. Require authenticated
absence during the outage, renewed voting and increased rewards after
catch-up. Compare the interrupted report from the restarted validator with
the observer's original report. At a later common signed height, require
identical reports on all five endpoints, both recipient balances intact,
two atoms burned and zero reserve issuance. Stop all processes, reopen
validator 3's actual ledger and check startup consistency. Query the
interrupted and final execution records in that journal. Both AppHash and
results must agree with the signed reports. Repeating historical requests
must leave the durable tip unchanged. Verify the five archives offline as
described in [the network guide](native-network.md).

The race detector covers the test controller and the interrupted validator
child. The other nodes and the restarted validator use a normal CLI build.

This exercises process failure on loopback. Hardware power loss, torn
writes and cross-host operation are outside the test. The separate
deterministic executor fixture above uses a different fee schedule.
