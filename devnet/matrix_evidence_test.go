//go:build devnet_integration && devnet_fault_matrix

package devnet

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const matrixEvidenceEnv = "QBTC_MATRIX_EVIDENCE_DIR"

type matrixTransfer struct {
	raw   []byte
	state utxo.Snapshot
}

type matrixEvidence struct {
	Scenario    string             `json:"scenario"`
	Manifest    []byte             `json:"manifest"`
	Checkpoints []matrixCheckpoint `json:"checkpoints"`
}

type matrixCheckpoint struct {
	Transaction []byte                     `json:"transaction"`
	Block       *types.Block               `json:"block"`
	Current     *types.SignedHeader        `json:"current"`
	Successor   *types.SignedHeader        `json:"successor"`
	Results     *ctypes.ResultBlockResults `json:"results"`
	Snapshot    abciapp.StateSnapshot      `json:"snapshot"`
}

func saveMatrixEvidence(t *testing.T, manifest *genesis.Manifest, node *localNode, transfers ...matrixTransfer) {
	t.Helper()
	dir := os.Getenv(matrixEvidenceEnv)
	if dir == "" {
		return
	}
	if !filepath.IsAbs(dir) {
		t.Fatalf("%s must be an absolute directory", matrixEvidenceEnv)
	}
	_, scenario, _ := strings.Cut(t.Name(), "/")
	evidence := matrixEvidence{Scenario: scenario, Manifest: manifest.CanonicalJSON()}
	for _, transfer := range transfers {
		checkpoint, err := captureMatrixCheckpoint(t.Context(), node, transfer)
		if err != nil {
			t.Fatal(err)
		}
		evidence.Checkpoints = append(evidence.Checkpoints, checkpoint)
	}
	if err := verifyMatrixEvidence(t, evidence, scenario, len(transfers)); err != nil {
		t.Fatal(err)
	}
	encoded, err := cmtjson.MarshalIndent(evidence, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, scenario+".json")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(append(encoded, '\n'))
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write evidence: %v; close evidence: %v", writeErr, closeErr)
	}
	t.Logf("retained %d signed checkpoints in %s", len(transfers), path)
}

func captureMatrixCheckpoint(ctx context.Context, node *localNode, transfer matrixTransfer) (matrixCheckpoint, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	state := transfer.state
	height := int64(state.Height)
	next := height + 1
	block, err := node.client.Block(ctx, &height)
	if err != nil {
		return matrixCheckpoint{}, fmt.Errorf("read block at %d: %w", height, err)
	}
	current, err := node.client.Commit(ctx, &height)
	if err != nil {
		return matrixCheckpoint{}, fmt.Errorf("read commit at %d: %w", height, err)
	}
	successor, err := node.client.Commit(ctx, &next)
	if err != nil {
		return matrixCheckpoint{}, fmt.Errorf("read successor at %d: %w", next, err)
	}
	results, err := node.client.BlockResults(ctx, &height)
	if err != nil {
		return matrixCheckpoint{}, fmt.Errorf("read results at %d: %w", height, err)
	}
	snapshot := abciapp.StateSnapshot{
		NetworkID: hex.EncodeToString(state.NetworkID[:]), ExecutionHeight: state.Height,
		AppHash: hex.EncodeToString(state.AppHash[:]), GenesisSupply: state.GenesisSupply.String(),
		BurnedFees: state.BurnedFees.String(), UTXOs: make([]abciapp.OutputRecord, 0, len(state.UTXOs)),
	}
	for outpoint, output := range state.UTXOs {
		snapshot.UTXOs = append(snapshot.UTXOs, abciapp.OutputRecord{
			TxID: hex.EncodeToString(outpoint.TxID[:]), Index: outpoint.Index, Amount: output.Amount.String(),
			ConditionType: output.ConditionType, OwnerID: hex.EncodeToString(output.OwnerID[:]),
		})
	}
	slices.SortFunc(snapshot.UTXOs, func(a, b abciapp.OutputRecord) int {
		if a.TxID != b.TxID {
			return strings.Compare(a.TxID, b.TxID)
		}
		if a.Index < b.Index {
			return -1
		}
		if a.Index > b.Index {
			return 1
		}
		return 0
	})
	return matrixCheckpoint{Transaction: transfer.raw, Block: block.Block, Current: &current.SignedHeader,
		Successor: &successor.SignedHeader, Results: results, Snapshot: snapshot}, nil
}

func verifyMatrixEvidence(t *testing.T, evidence matrixEvidence, scenario string, checkpointCount int) error {
	t.Helper()
	if evidence.Scenario != scenario || len(evidence.Checkpoints) != checkpointCount {
		return fmt.Errorf("expected %s with %d checkpoints", scenario, checkpointCount)
	}
	manifest, err := genesis.Parse(evidence.Manifest)
	if err != nil {
		return fmt.Errorf("read genesis manifest: %w", err)
	}
	verifier := NewVerifier(manifest)
	previous := make(map[utxo.Outpoint]utxo.Output)
	initialTx := utxo.GenesisTxID(manifest.NetworkID())
	for index, output := range manifest.LedgerGenesis().Allocations {
		previous[utxo.Outpoint{TxID: initialTx, Index: uint32(index)}] = output
	}
	var lastHeight uint64
	for i, checkpoint := range evidence.Checkpoints {
		height := checkpoint.Snapshot.ExecutionHeight
		if height <= lastHeight {
			return fmt.Errorf("checkpoint %d: execution heights are not increasing", i+1)
		}
		report, err := verifier.VerifySnapshot(checkpoint.Snapshot, checkpoint.Block, checkpoint.Current, checkpoint.Successor, checkpoint.Results)
		if err != nil {
			return fmt.Errorf("checkpoint %d: %w", i+1, err)
		}
		if len(checkpoint.Block.Txs) != 1 || !bytes.Equal(checkpoint.Block.Txs[0], checkpoint.Transaction) {
			return fmt.Errorf("checkpoint %d: committed transfer differs from the submitted bytes", i+1)
		}
		id, transport, err := verifier.VerifyTransaction(int64(height), checkpoint.Current, checkpoint.Transaction, checkpoint.Block.Txs.Proof(0))
		if err != nil {
			return fmt.Errorf("checkpoint %d: %w", i+1, err)
		}
		tx, err := utxo.DecodeTransaction(checkpoint.Transaction)
		if err != nil {
			return err
		}
		for _, input := range tx.Inputs {
			if _, exists := previous[input]; !exists {
				return fmt.Errorf("checkpoint %d: input absent from preceding authenticated state", i+1)
			}
			delete(previous, input)
		}
		for index, output := range tx.Outputs {
			previous[utxo.Outpoint{TxID: id, Index: uint32(index)}] = output
		}
		fee := testQBTC(t, 1)
		if i == checkpointCount-1 {
			fee = testQBTC(t, 2)
		}
		if !maps.Equal(report.State.UTXOs, previous) || report.State.BurnedFees != fee {
			return fmt.Errorf("checkpoint %d: wrong UTXOs or cumulative burned fees", i+1)
		}
		t.Logf("checkpoint %d: height %d, transaction %x / %x, AppHash %x, results hash %x, burned fees %s",
			i+1, height, id, transport, report.State.AppHash, report.ResultsHash, fee)
		lastHeight = height
	}
	return nil
}

func TestVerifyRetainedMatrixEvidence(t *testing.T) {
	dir := os.Getenv(matrixEvidenceEnv)
	if dir == "" {
		t.Skipf("set %s to a retained outage matrix evidence directory", matrixEvidenceEnv)
	}
	networks := make(map[string]string)
	verify := func(scenario string, checkpointCount int) {
		t.Run(scenario, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, scenario+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var evidence matrixEvidence
			if err := cmtjson.Unmarshal(raw, &evidence); err != nil {
				t.Fatal(err)
			}
			if err := verifyMatrixEvidence(t, evidence, scenario, checkpointCount); err != nil {
				t.Fatal(err)
			}
			network := evidence.Checkpoints[0].Snapshot.NetworkID
			if previous, exists := networks[network]; exists {
				t.Fatalf("scenario reuses the authenticated network from %s", previous)
			}
			networks[network] = scenario
		})
	}
	for i := 1; i <= 4; i++ {
		verify(fmt.Sprintf("offline-%d", i), 2)
		for j := i + 1; j <= 4; j++ {
			verify(fmt.Sprintf("pair-%d-%d", i, j), 3)
		}
	}
}
