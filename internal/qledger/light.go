package qledger

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	gogotypes "github.com/cosmos/gogoproto/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
)

// Light authenticates individual checkpoints under QNR2's fixed validator
// set. Callers enforce minimum height, freshness and rollback policy.
type Light struct {
	genesis   time.Time
	consensus []byte
	verifier  finality.Verifier
}

// NewLight derives all trust parameters from the externally pinned manifest.
func NewLight(manifest []byte) (*Light, error) {
	doc, err := EngineGenesis(manifest)
	if err != nil {
		return nil, err
	}
	chain, err := proofChain(doc)
	if err != nil {
		return nil, err
	}
	return &Light{
		genesis: doc.GenesisTime, consensus: chain.ConsensusParams.Hash(),
		verifier: finality.Verifier{ChainID: doc.ChainID, AppVersion: AppVersion, Validators: chain.Validators},
	}, nil
}

// VerifyHeader verifies every non-absent signature, including nil votes.
// This authenticates header fields without downloading or executing the block.
func (l *Light) VerifyHeader(height int64, signed *types.SignedHeader) error {
	if l == nil || l.verifier.Validators == nil || signed == nil || signed.Header == nil || height < 1 || signed.Height != height {
		return errors.New("missing QNR2 header at requested height")
	}
	h := signed.Header
	if _, err := gogotypes.TimestampProto(h.Time); err != nil {
		return err
	}
	if !bytes.Equal(h.ConsensusHash, l.consensus) || !l.verifier.Validators.HasAddress(h.ProposerAddress) ||
		len(h.AppHash) != 32 || len(h.LastResultsHash) != 32 || len(h.DataHash) != 32 ||
		len(h.EvidenceHash) != 32 || len(h.LastCommitHash) != 32 {
		return errors.New("inconsistent QNR2 header")
	}
	if height == 1 {
		if !h.Time.Equal(l.genesis) || !h.LastBlockID.IsZero() ||
			!bytes.Equal(h.LastCommitHash, (&types.Commit{}).Hash()) || !bytes.Equal(h.LastResultsHash, sm.TxResultsHash(nil)) {
			return errors.New("inconsistent initial header")
		}
	} else if !h.Time.After(l.genesis) || !h.LastBlockID.IsComplete() {
		return errors.New("inconsistent QNR2 parent")
	}
	if err := proofSlots(l.verifier.Validators, signed.Commit); err != nil {
		return fmt.Errorf("QNR2 decision slots: %w", err)
	}
	return l.verifier.VerifyCommit(height, signed)
}

// VerifyCoins authenticates the requested outpoints in order at execution
// height response.Height. A nil entry proves absence under this single root.
func (l *Light) VerifyCoins(points []utxo.Outpoint, response *abci.ResponseQuery, successor *types.SignedHeader) ([]*Coin, error) {
	key, err := EncodePoints(points)
	if err != nil {
		return nil, err
	}
	if response == nil || response.Code != 0 || response.Height < 1 || response.Height == math.MaxInt64 ||
		!bytes.Equal(response.Key, key) || response.ProofOps == nil || len(response.ProofOps.Ops) != len(points) ||
		response.Index != 0 || response.Log != "" || response.Info != "" || response.Codespace != "" {
		return nil, errors.New("unexpected QNR2 proof response")
	}
	if err := l.VerifyHeader(response.Height+1, successor); err != nil {
		return nil, err
	}
	root := [32]byte(successor.AppHash)
	coins := make([]*Coin, len(points))
	raw := response.Value
	for i, p := range points {
		op := response.ProofOps.Ops[i]
		if op.Type != proofType || !bytes.Equal(op.Key, coinKey(p)) || len(raw) == 0 {
			return nil, utxo.ErrEncoding
		}
		var value []byte
		switch raw[0] {
		case 0:
			raw = raw[1:]
		case 1:
			if len(raw) < 1+coinSize {
				return nil, utxo.ErrEncoding
			}
			value, raw = raw[1:1+coinSize], raw[1+coinSize:]
			c, err := decodeCoin(value)
			if err != nil {
				return nil, err
			}
			coins[i] = &c
		default:
			return nil, utxo.ErrEncoding
		}
		if err := qtree.Verify(root, op.Key, value, op.Data); err != nil {
			return nil, fmt.Errorf("outpoint %d: %w", i, err)
		}
	}
	if len(raw) != 0 {
		return nil, utxo.ErrEncoding
	}
	return coins, nil
}

// VerifyReceipt checks inclusion of the exact signed transaction identified
// by its CometBFT hash and QNR2's ordered all-success result commitment.
func (l *Light) VerifyReceipt(hash utxo.Hash, result *ctypes.ResultTx, current, successor *types.SignedHeader) error {
	if result == nil || result.Height < 1 || result.Height == math.MaxInt64 || len(result.Tx) == 0 ||
		len(result.Tx) > utxo.MaxTransactionBytes || !bytes.Equal(hash[:], result.Hash) ||
		sha256.Sum256(result.Tx) != hash || !bytes.Equal(result.Tx, result.Proof.Data) {
		return errors.New("unexpected QNR2 transaction")
	}
	p := result.Proof.Proof
	if p.Total < 1 || p.Total > utxo.MaxBlockInputs || p.Index != int64(result.Index) || p.Index >= p.Total {
		return errors.New("invalid QNR2 transaction position")
	}
	if err := p.ValidateBasic(); err != nil {
		return err
	}
	if err := l.VerifyHeader(result.Height, current); err != nil {
		return err
	}
	if err := l.VerifyHeader(result.Height+1, successor); err != nil {
		return err
	}
	if !successor.LastBlockID.Equals(current.Commit.BlockID) || !successor.Time.After(current.Time) {
		return errors.New("inconsistent QNR2 receipt link")
	}
	if err := result.Proof.Validate(current.DataHash); err != nil {
		return err
	}

	// Every result must be the canonical empty success. Use the RPC result
	// only at the proven position and derive all others from this invariant.
	results := make([]*abci.ExecTxResult, p.Total)
	for i := range results {
		results[i] = &abci.ExecTxResult{}
	}
	results[result.Index] = &result.TxResult
	root, err := finality.ResultCommitment(len(results), results)
	if err != nil {
		return err
	}
	if !bytes.Equal(successor.LastResultsHash, root) {
		return errors.New("inconsistent QNR2 result commitment")
	}
	return nil
}
