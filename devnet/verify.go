package devnet

import (
	"bytes"
	"fmt"
	"reflect"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	gogotypes "github.com/cosmos/gogoproto/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

// Verifier authenticates blocks against the fixed validator set from genesis.
type Verifier struct {
	chainID    string
	networkID  utxo.Hash
	supply     uint64
	validators *types.ValidatorSet
}

// NewVerifier builds a verifier from a validated genesis manifest.
func NewVerifier(manifest *genesis.Manifest) *Verifier {
	trusted := manifest.CometGenesis()
	validators := make([]*types.Validator, len(trusted.Validators))
	for i, validator := range trusted.Validators {
		validators[i] = types.NewValidator(validator.PubKey, validator.Power)
	}
	var supply uint64
	for _, allocation := range manifest.LedgerGenesis().Allocations {
		supply += allocation.Amount
	}
	return &Verifier{chainID: trusted.ChainID, networkID: manifest.NetworkID(), supply: supply,
		validators: types.NewValidatorSet(validators)}
}

// VerifyCommit checks every non-absent slot, including signed nil votes.
func (v *Verifier) VerifyCommit(height int64, signed *types.SignedHeader) error {
	if height < 1 || signed == nil || signed.Header == nil || signed.Commit == nil || signed.Height != height {
		return fmt.Errorf("missing signed header at expected height %d", height)
	}
	if err := signed.ValidateBasic(v.chainID); err != nil {
		return err
	}
	if !signed.Commit.BlockID.IsComplete() {
		return fmt.Errorf("incomplete committed block ID")
	}
	if err := signed.Commit.BlockID.ValidateBasic(); err != nil {
		return err
	}
	expected := v.validators.Hash()
	if !bytes.Equal(signed.ValidatorsHash, expected) || !bytes.Equal(signed.NextValidatorsHash, expected) ||
		signed.Version.App != utxo.AppVersion {
		return fmt.Errorf("header does not match the trusted validator set or application version")
	}
	if err := checkCommitTimestamps(signed.Commit); err != nil {
		return err
	}
	return v.validators.VerifyCommit(v.chainID, signed.Commit.BlockID, height, signed.Commit)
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

// VerifyTransaction binds the exact broadcast bytes to an authenticated header.
func (v *Verifier) VerifyTransaction(height int64, signed *types.SignedHeader, raw []byte, proof types.TxProof) (utxo.Hash, utxo.Hash, error) {
	if err := v.VerifyCommit(height, signed); err != nil {
		return utxo.Hash{}, utxo.Hash{}, err
	}
	if !bytes.Equal(proof.Data, raw) {
		return utxo.Hash{}, utxo.Hash{}, fmt.Errorf("proof does not contain the broadcast transaction")
	}
	if proof.Proof.Total <= 0 || proof.Proof.Total > utxo.MaxBlockInputs || proof.Proof.Index >= proof.Proof.Total {
		return utxo.Hash{}, utxo.Hash{}, fmt.Errorf("transaction proof is outside the devnet block limits")
	}
	if err := proof.Proof.ValidateBasic(); err != nil {
		return utxo.Hash{}, utxo.Hash{}, err
	}
	if err := proof.Validate(signed.DataHash); err != nil {
		return utxo.Hash{}, utxo.Hash{}, err
	}
	tx, err := utxo.DecodeTransaction(raw)
	if err != nil {
		return utxo.Hash{}, utxo.Hash{}, err
	}
	if tx.NetworkID != v.networkID {
		return utxo.Hash{}, utxo.Hash{}, utxo.ErrNetwork
	}
	return utxo.TransactionIDs(raw)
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
