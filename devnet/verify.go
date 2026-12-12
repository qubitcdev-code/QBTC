package devnet

import (
	"bytes"
	"fmt"

	abci "github.com/cometbft/cometbft/abci/types"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

// Verifier authenticates blocks against the fixed validator set from genesis.
type Verifier struct {
	chainID    string
	networkID  utxo.Hash
	supply     utxo.Amount
	validators *types.ValidatorSet
}

// NewVerifier builds a verifier from a validated genesis manifest.
func NewVerifier(manifest *genesis.Manifest) *Verifier {
	trusted := manifest.CometGenesis()
	validators := make([]*types.Validator, len(trusted.Validators))
	for i, validator := range trusted.Validators {
		validators[i] = types.NewValidator(validator.PubKey, validator.Power)
	}
	return &Verifier{chainID: trusted.ChainID, networkID: manifest.NetworkID(), supply: manifest.Supply(),
		validators: types.NewValidatorSet(validators)}
}

func (v *Verifier) blocks() *finality.Verifier {
	return &finality.Verifier{ChainID: v.chainID, AppVersion: utxo.AppVersion, Validators: v.validators}
}

// VerifyCommit checks every non-absent slot, including signed nil votes.
func (v *Verifier) VerifyCommit(height int64, signed *types.SignedHeader) error {
	return v.blocks().VerifyCommit(height, signed)
}

// VerifyBlock checks the commit and independently derives the full block ID.
func (v *Verifier) VerifyBlock(height int64, signed *types.SignedHeader, block *types.Block) error {
	return v.blocks().VerifyBlock(height, signed, block)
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
	return finality.ResultCommitment(count, results)
}
