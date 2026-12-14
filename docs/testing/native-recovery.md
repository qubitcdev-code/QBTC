# Local QNR1 application recovery

Run from the repository root with the Go version in go.mod.

```sh
go run ./docs/protocol/native-v1 | cmp docs/protocol/testdata/native-v1/vectors.json -
go test -race -count=1 -v -run '^TestStore' ./internal/nativelab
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
