// Package finality verifies fixed-set CometBFT histories against trusted parameters.
package finality

import (
	"bytes"
	"fmt"
	"reflect"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	gogotypes "github.com/cosmos/gogoproto/types"
)

// Verifier holds the expected chain, version and voting powers from trusted genesis.
type Verifier struct {
	ChainID    string
	AppVersion uint64
	Validators *types.ValidatorSet
}

// VerifyCommit checks every non-absent slot, including signed nil votes.
func (v *Verifier) VerifyCommit(height int64, signed *types.SignedHeader) error {
	if height < 1 || signed == nil || signed.Header == nil || signed.Commit == nil || signed.Height != height {
		return fmt.Errorf("missing signed header at expected height %d", height)
	}
	if err := signed.ValidateBasic(v.ChainID); err != nil {
		return err
	}
	if !signed.Commit.BlockID.IsComplete() {
		return fmt.Errorf("incomplete committed block ID")
	}
	if err := signed.Commit.BlockID.ValidateBasic(); err != nil {
		return err
	}
	expected := v.Validators.Hash()
	if !bytes.Equal(signed.ValidatorsHash, expected) || !bytes.Equal(signed.NextValidatorsHash, expected) ||
		signed.Version.App != v.AppVersion {
		return fmt.Errorf("header does not match the trusted validator set or application version")
	}
	if err := checkCommitTimestamps(signed.Commit); err != nil {
		return err
	}
	return v.Validators.VerifyCommit(v.ChainID, signed.Commit.BlockID, height, signed.Commit)
}

// VerifyBlock checks the commit and independently derives the full block ID.
func (v *Verifier) VerifyBlock(height int64, signed *types.SignedHeader, block *types.Block) error {
	if err := v.VerifyCommit(height, signed); err != nil {
		return err
	}
	if block == nil || block.LastCommit == nil {
		return fmt.Errorf("incomplete supplied block")
	}
	if err := checkCommitTimestamps(block.LastCommit); err != nil {
		return err
	}
	for _, ev := range block.Evidence.Evidence {
		if ev == nil || reflect.ValueOf(ev).IsZero() {
			return fmt.Errorf("nil block evidence")
		}
	}
	parts, err := block.MakePartSet(types.BlockPartSizeBytes)
	if err != nil {
		return err
	}
	id := types.BlockID{Hash: block.Header.Hash(), PartSetHeader: parts.Header()}
	if !id.Equals(signed.Commit.BlockID) {
		return fmt.Errorf("supplied block does not match the full committed block ID")
	}
	return block.ValidateBasic()
}

func checkCommitTimestamps(commit *types.Commit) error {
	for index, signature := range commit.Signatures {
		if _, err := gogotypes.TimestampProto(signature.Timestamp); err != nil {
			return fmt.Errorf("invalid timestamp in commit slot %d: %w", index, err)
		}
	}
	return nil
}

// ResultCommitment checks every specified ABCI result field before computing
// CometBFT's ordered transaction-results commitment.
func ResultCommitment(count int, results []*abci.ExecTxResult) ([]byte, error) {
	if len(results) != count {
		return nil, fmt.Errorf("got %d transaction results for %d transactions", len(results), count)
	}
	for index, result := range results {
		if result == nil || result.Code != 0 || len(result.Data) != 0 || result.GasWanted != 0 ||
			result.GasUsed != 0 || result.Log != "" || result.Info != "" || result.Codespace != "" || len(result.Events) != 0 {
			return nil, fmt.Errorf("transaction result %d does not match the QBTC success format", index)
		}
	}
	return state.TxResultsHash(results), nil
}
