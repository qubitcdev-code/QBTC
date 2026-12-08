package devnet

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	"github.com/gowebpki/jcs"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
)

// ParseSnapshot reads the diagnostic state exported by the application and
// checks the shape and encoding of every field before authenticating it.
func ParseSnapshot(raw []byte) (abciapp.StateSnapshot, error) {
	var snapshot abciapp.StateSnapshot
	if _, err := jcs.Transform(raw); err != nil {
		return snapshot, fmt.Errorf("invalid state snapshot JSON: %w", err)
	}
	fields, err := snapshotFields(raw, "network_id", "execution_height", "app_hash", "genesis_supply", "burned_fees", "utxos")
	if err != nil {
		return snapshot, err
	}
	var outputs []json.RawMessage
	if err := json.Unmarshal(fields["utxos"], &outputs); err != nil {
		return snapshot, fmt.Errorf("invalid state output list: %w", err)
	}
	for i, output := range outputs {
		if _, err := snapshotFields(output, "tx_id", "index", "amount", "condition_type", "owner_id"); err != nil {
			return snapshot, fmt.Errorf("invalid snapshot output %d: %w", i, err)
		}
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return snapshot, fmt.Errorf("decode state snapshot: %w", err)
	}
	return snapshot, nil
}

func snapshotFields(raw []byte, expected ...string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if len(fields) != len(expected) {
		return nil, fmt.Errorf("unexpected fields in snapshot object")
	}
	for _, name := range expected {
		if value := fields[name]; len(value) == 0 || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("missing snapshot field %s", name)
		}
	}
	return fields, nil
}

// SnapshotReport contains state and result hashes authenticated by the signed successor.
type SnapshotReport struct {
	State       utxo.Snapshot
	ResultsHash []byte
}

// VerifySnapshot authenticates the supplied snapshot and results from block H
// against the genesis-derived validator set and the signed successor at H+1.
func (v *Verifier) VerifySnapshot(snapshot abciapp.StateSnapshot, block *types.Block,
	current, successor *types.SignedHeader, results *ctypes.ResultBlockResults,
) (SnapshotReport, error) {
	if snapshot.ExecutionHeight < 1 || snapshot.ExecutionHeight >= math.MaxInt64 {
		return SnapshotReport{}, fmt.Errorf("snapshot height must be positive and have a signed successor")
	}
	height := int64(snapshot.ExecutionHeight)
	if err := v.VerifyBlock(height, current, block); err != nil {
		return SnapshotReport{}, err
	}
	if err := v.VerifyCommit(height+1, successor); err != nil {
		return SnapshotReport{}, err
	}
	if !successor.LastBlockID.Equals(current.Commit.BlockID) {
		return SnapshotReport{}, fmt.Errorf("signed successor does not link to the supplied block")
	}
	if results == nil || results.Height != height || len(results.FinalizeBlockEvents) != 0 ||
		len(results.ValidatorUpdates) != 0 || results.ConsensusParamUpdates != nil {
		return SnapshotReport{}, fmt.Errorf("results do not match the expected execution height and metadata")
	}
	resultHash, err := ResultCommitment(len(block.Txs), results.TxsResults)
	if err != nil {
		return SnapshotReport{}, err
	}
	if !bytes.Equal(resultHash, successor.LastResultsHash) {
		return SnapshotReport{}, fmt.Errorf("results hash does not match the signed successor")
	}
	state, err := v.decodeSnapshot(snapshot)
	if err != nil {
		return SnapshotReport{}, err
	}
	if !bytes.Equal(state.AppHash[:], successor.AppHash) || !bytes.Equal(state.AppHash[:], results.AppHash) {
		return SnapshotReport{}, fmt.Errorf("snapshot AppHash does not match authenticated execution")
	}
	state.LastBlockHash = utxo.Hash(current.Commit.BlockID.Hash)
	state.TransactionCount = uint32(len(block.Txs))
	return SnapshotReport{State: state, ResultsHash: resultHash}, nil
}

func (v *Verifier) decodeSnapshot(input abciapp.StateSnapshot) (utxo.Snapshot, error) {
	network, err := snapshotHash(input.NetworkID)
	if err != nil || network != v.networkID {
		return utxo.Snapshot{}, fmt.Errorf("snapshot network does not match the trusted manifest")
	}
	supply, err := snapshotAmount(input.GenesisSupply)
	if err != nil || supply != v.supply {
		return utxo.Snapshot{}, fmt.Errorf("snapshot genesis supply does not match the trusted manifest")
	}
	burned, err := snapshotAmount(input.BurnedFees)
	if err != nil {
		return utxo.Snapshot{}, fmt.Errorf("invalid snapshot burned fees: %w", err)
	}
	snapshot := utxo.Snapshot{
		State: utxo.State{Initialized: true, Height: input.ExecutionHeight, NetworkID: network,
			GenesisSupply: supply, BurnedFees: burned},
		UTXOs: make(map[utxo.Outpoint]utxo.Output, len(input.UTXOs)),
	}
	for i, entry := range input.UTXOs {
		id, txErr := snapshotHash(entry.TxID)
		owner, ownerErr := snapshotHash(entry.OwnerID)
		amount, amountErr := snapshotAmount(entry.Amount)
		if txErr != nil || ownerErr != nil || amountErr != nil || amount == 0 || entry.ConditionType != utxo.ConditionMLDSA65 {
			return utxo.Snapshot{}, fmt.Errorf("malformed snapshot output %d", i)
		}
		outpoint := utxo.Outpoint{TxID: id, Index: entry.Index}
		if _, exists := snapshot.UTXOs[outpoint]; exists {
			return utxo.Snapshot{}, fmt.Errorf("duplicate snapshot outpoint at output %d", i)
		}
		snapshot.UTXOs[outpoint] = utxo.Output{Amount: amount, OwnerID: owner, ConditionType: entry.ConditionType}
	}
	appHash, err := utxo.SnapshotCommitment(snapshot)
	if err != nil {
		return utxo.Snapshot{}, fmt.Errorf("snapshot monetary invariant: %w", err)
	}
	claimed, err := snapshotHash(input.AppHash)
	if err != nil || claimed != appHash {
		return utxo.Snapshot{}, fmt.Errorf("snapshot AppHash does not match its contents")
	}
	snapshot.AppHash = appHash
	return snapshot, nil
}

func snapshotHash(value string) (utxo.Hash, error) {
	raw, err := hex.DecodeString(value)
	if err != nil || len(raw) != len(utxo.Hash{}) || value != hex.EncodeToString(raw) {
		return utxo.Hash{}, fmt.Errorf("expected 64 lowercase hexadecimal digits")
	}
	return utxo.Hash(raw), nil
}

func snapshotAmount(value string) (uint64, error) {
	amount, err := strconv.ParseUint(value, 10, 63)
	if err != nil || value != strconv.FormatUint(amount, 10) {
		return 0, fmt.Errorf("expected a canonical decimal amount")
	}
	return amount, nil
}
