package devnet

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
)

func TestAuthenticatedSnapshot(t *testing.T) {
	verifier, keys := verifierFixture(t)
	vote := types.BlockIDFlagCommit
	flags := [4]types.BlockIDFlag{vote, vote, vote, types.BlockIDFlagAbsent}
	first := signFixture(t, verifier, keys, flags)
	block := types.MakeBlock(1, nil, &types.Commit{}, nil)
	block.Header = *first.Header
	// Recompute the data and commit hashes after setting the fixture header.
	_ = block.Hash()
	parts, err := block.MakePartSet(types.BlockPartSizeBytes)
	if err != nil {
		t.Fatal(err)
	}
	current := signFixtureHeader(t, verifier, keys, flags, &block.Header, parts.Header())

	id := utxo.GenesisTxID(verifier.networkID)
	owner := utxo.Hash{1, 2, 3}
	spot := utxo.Snapshot{
		State: utxo.State{Initialized: true, Height: 1, NetworkID: verifier.networkID, GenesisSupply: verifier.supply},
		UTXOs: map[utxo.Outpoint]utxo.Output{
			{TxID: id}: {Amount: verifier.supply, ConditionType: utxo.ConditionMLDSA65, OwnerID: owner},
		},
	}
	appHash, err := utxo.SnapshotCommitment(spot)
	if err != nil {
		t.Fatal(err)
	}
	resultHash, err := ResultCommitment(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	successorHeader := block.Header
	successorHeader.Height = 2
	successorHeader.Time = successorHeader.Time.Add(time.Second)
	successorHeader.LastBlockID = current.Commit.BlockID
	successorHeader.AppHash = appHash[:]
	successorHeader.LastResultsHash = resultHash
	successor := signFixtureHeader(t, verifier, keys, flags, &successorHeader, parts.Header())
	results := &ctypes.ResultBlockResults{Height: 1, AppHash: appHash[:]}
	snapshot := abciapp.StateSnapshot{
		NetworkID: hex.EncodeToString(verifier.networkID[:]), ExecutionHeight: 1, AppHash: hex.EncodeToString(appHash[:]),
		GenesisSupply: verifier.supply.String(), BurnedFees: "0",
		UTXOs: []abciapp.OutputRecord{{TxID: hex.EncodeToString(id[:]), Index: 0, Amount: verifier.supply.String(),
			ConditionType: utxo.ConditionMLDSA65, OwnerID: hex.EncodeToString(owner[:])}},
	}
	report, err := verifier.VerifySnapshot(snapshot, block, current, successor, results)
	if err != nil || report.State.AppHash != appHash || !bytes.Equal(report.ResultsHash, resultHash) ||
		report.State.UTXOs[utxo.Outpoint{TxID: id}] != spot.UTXOs[utxo.Outpoint{TxID: id}] {
		t.Fatalf("failed to authenticate complete state: %v", err)
	}

	for _, tc := range []struct {
		name   string
		mutate func(*abciapp.StateSnapshot)
	}{
		{"wrong network", func(s *abciapp.StateSnapshot) { s.NetworkID = strings.Repeat("0", 64) }},
		{"wrong height", func(s *abciapp.StateSnapshot) { s.ExecutionHeight++ }},
		{"wrong supply", func(s *abciapp.StateSnapshot) { s.GenesisSupply = "10" }},
		{"wrong burned fees", func(s *abciapp.StateSnapshot) { s.BurnedFees = "1" }},
		{"duplicate outpoint", func(s *abciapp.StateSnapshot) { s.UTXOs = append(s.UTXOs, s.UTXOs[0]) }},
		{"added outpoint", func(s *abciapp.StateSnapshot) {
			added := s.UTXOs[0]
			added.Index++
			s.UTXOs = append(s.UTXOs, added)
		}},
		{"omitted outpoint", func(s *abciapp.StateSnapshot) { s.UTXOs = nil }},
		{"wrong owner", func(s *abciapp.StateSnapshot) { s.UTXOs[0].OwnerID = strings.Repeat("0", 64) }},
		{"wrong amount", func(s *abciapp.StateSnapshot) { s.UTXOs[0].Amount = "1" }},
		{"invalid amount", func(s *abciapp.StateSnapshot) { s.UTXOs[0].Amount = "00" }},
		{"overflow amount", func(s *abciapp.StateSnapshot) { s.UTXOs[0].Amount = "92233720368547758070000000001" }},
		{"malformed outpoint", func(s *abciapp.StateSnapshot) { s.UTXOs[0].TxID = "00" }},
		{"unknown condition", func(s *abciapp.StateSnapshot) { s.UTXOs[0].ConditionType = 0 }},
		{"self-consistent substitute", func(s *abciapp.StateSnapshot) {
			changed := utxo.Hash{9}
			changedHash, err := utxo.SnapshotCommitment(utxo.Snapshot{State: spot.State, UTXOs: map[utxo.Outpoint]utxo.Output{
				{TxID: id}: {Amount: verifier.supply, ConditionType: utxo.ConditionMLDSA65, OwnerID: changed},
			}})
			if err != nil {
				t.Fatal(err)
			}
			s.UTXOs[0].OwnerID = hex.EncodeToString(changed[:])
			s.AppHash = hex.EncodeToString(changedHash[:])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			altered := snapshot
			altered.UTXOs = slices.Clone(snapshot.UTXOs)
			tc.mutate(&altered)
			if _, err := verifier.VerifySnapshot(altered, block, current, successor, results); err == nil {
				t.Fatal("accepted altered state evidence")
			}
		})
	}

	if _, err := verifier.VerifySnapshot(snapshot, block, current, nil, results); err == nil ||
		!strings.Contains(err.Error(), "missing signed header") {
		t.Fatalf("accepted a snapshot without its signed successor: %v", err)
	}

	wrongLink := successorHeader
	wrongLink.LastBlockID.PartSetHeader.Hash = bytes.Repeat([]byte{1}, 32)
	if _, err := verifier.VerifySnapshot(snapshot, block, current,
		signFixtureHeader(t, verifier, keys, flags, &wrongLink, parts.Header()), results); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("accepted mismatched predecessor part-set hash: %v", err)
	}
	wrongResultHash := successorHeader
	wrongResultHash.LastResultsHash = bytes.Repeat([]byte{1}, 32)
	if _, err := verifier.VerifySnapshot(snapshot, block, current,
		signFixtureHeader(t, verifier, keys, flags, &wrongResultHash, parts.Header()), results); err == nil || !strings.Contains(err.Error(), "results hash") {
		t.Fatalf("accepted mismatched signed results hash: %v", err)
	}
	replacement := *results
	replacement.TxsResults = []*abci.ExecTxResult{{}}
	if _, err := verifier.VerifySnapshot(snapshot, block, current, successor, &replacement); err == nil {
		t.Fatal("accepted substituted result list")
	}
}

func TestParseSnapshot(t *testing.T) {
	snapshot := abciapp.StateSnapshot{ExecutionHeight: 1, UTXOs: []abciapp.OutputRecord{{Index: 0}}}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseSnapshot(raw); err != nil {
		t.Fatal(err)
	}
	for _, malformed := range []string{
		strings.Replace(string(raw), `"index":0`, `"index":null`, 1),
		strings.Replace(string(raw), `"index":0`, `"index":0,"index":1`, 1),
		strings.Replace(string(raw), `"index":0`, `"wrong_field":0`, 1),
		strings.Replace(string(raw), `"execution_height":1`, `"execution_height":1,"execution_height":2`, 1),
	} {
		if _, err := ParseSnapshot([]byte(malformed)); err == nil {
			t.Fatalf("accepted malformed snapshot %s", malformed)
		}
	}
}
