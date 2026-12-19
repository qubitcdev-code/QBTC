package qledger

import (
	"bytes"
	"fmt"
	"time"

	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	gogotypes "github.com/cosmos/gogoproto/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
)

// Vote sign bytes do not contain the validator address. Bind each supplied
// address to its slot independently, including signed nil votes.
func proofSlots(set *types.ValidatorSet, commit *types.Commit) error {
	if commit == nil || len(commit.Signatures) != set.Size() || commit.Round < 0 {
		return errInvalid
	}
	for i, sig := range commit.Signatures {
		if err := sig.ValidateBasic(); err != nil {
			return err
		}
		if sig.BlockIDFlag != types.BlockIDFlagAbsent && !bytes.Equal(sig.ValidatorAddress, set.Validators[i].Address) {
			return errInvalid
		}
	}
	return nil
}

func proofChain(doc *types.GenesisDoc) (sm.State, error) {
	if doc == nil || doc.InitialHeight != 1 || doc.GenesisTime.IsZero() || len(doc.Validators) != 4 ||
		doc.ConsensusParams == nil || doc.ConsensusParams.Version.App != AppVersion {
		return sm.State{}, utxo.ErrGenesis
	}
	for i, v := range doc.Validators {
		key, ok := v.PubKey.(ml.PubKey)
		if !ok || len(key.Bytes()) != ml.PubKeySize || len(v.Address) != 20 ||
			v.Power <= 0 || v.Power > types.MaxTotalVotingPower/4 || v.Power != doc.Validators[0].Power ||
			(i > 0 && bytes.Compare(doc.Validators[i-1].Address, v.Address) >= 0) {
			return sm.State{}, utxo.ErrGenesis
		}
	}
	return sm.MakeGenesisState(doc)
}

// VerifyBlock authenticates one decision against an externally pinned
// EngineGenesis document. prev must be the previously verified block, or nil
// at height one. The caller must compare AppHash and LastResultsHash to the
// prior independent execution before accepting the returned inputs.
func VerifyBlock(doc *types.GenesisDoc, prev, b *types.Block, commit *types.Commit) (Block, error) {
	if prev == nil {
		return verifyLinkedBlock(doc, nil, b, commit)
	}
	if doc == nil || b == nil || b.Height < 2 || prev.LastCommit == nil || prev.Height != b.Height-1 || prev.ChainID != doc.ChainID {
		return Block{}, errInvalid
	}
	parts, err := prev.MakePartSet(types.BlockPartSizeBytes)
	if err != nil {
		return Block{}, err
	}
	parent := blockParent{types.BlockID{Hash: prev.Header.Hash(), PartSetHeader: parts.Header()}, prev.Time}
	return verifyLinkedBlock(doc, &parent, b, commit)
}

// A verified snapshot has the parent time and its signed successor's
// complete parent ID even when the parent body has already been pruned.
type blockParent struct {
	id types.BlockID
	at time.Time
}

func verifyLinkedBlock(doc *types.GenesisDoc, prev *blockParent, b *types.Block, commit *types.Commit) (Block, error) {
	if b == nil || b.LastCommit == nil || b.Height < 1 ||
		len(b.AppHash) != 32 || len(b.LastResultsHash) != 32 {
		return Block{}, errInvalid
	}
	if _, err := gogotypes.TimestampProto(b.Time); err != nil {
		return Block{}, err
	}
	chain, err := proofChain(doc)
	if err != nil {
		return Block{}, err
	}
	chain.Version.Consensus.App = AppVersion
	if err := proofSlots(chain.Validators, commit); err != nil {
		return Block{}, fmt.Errorf("decision slots: %w", err)
	}
	if b.Height == 1 {
		c := b.LastCommit
		if prev != nil || len(c.Signatures) != 0 || c.Height != 0 || c.Round != 0 || !c.BlockID.IsZero() {
			return Block{}, errInvalid
		}
	} else {
		if prev == nil {
			return Block{}, errInvalid
		}
		if err := proofSlots(chain.Validators, b.LastCommit); err != nil {
			return Block{}, fmt.Errorf("embedded slots: %w", err)
		}
		chain.LastBlockID = prev.id
		chain.LastBlockHeight = b.Height - 1
		chain.LastBlockTime = prev.at
		chain.LastValidators = chain.Validators
	}
	verifier := finality.Verifier{ChainID: chain.ChainID, AppVersion: AppVersion, Validators: chain.Validators}
	signed := &types.SignedHeader{Header: &b.Header, Commit: commit}
	if err := verifier.VerifyBlock(b.Height, signed, b); err != nil {
		return Block{}, fmt.Errorf("decision %d: %w", b.Height, err)
	}
	// The replay caller owns the prior execution commitments. Use the engine
	// here to validate the parent quorum, median time and consensus parameters.
	chain.AppHash = b.AppHash
	chain.LastResultsHash = b.LastResultsHash
	if err := chain.ValidateBlock(b); err != nil {
		return Block{}, fmt.Errorf("link %d: %w", b.Height, err)
	}
	input := Block{Height: b.Height, Time: b.Time, Hash: utxo.Hash(commit.BlockID.Hash)}
	for _, tx := range b.Txs {
		input.Transactions = append(input.Transactions, bytes.Clone(tx))
	}
	for i, sig := range b.LastCommit.Signatures {
		v := chain.Validators.Validators[i]
		input.Votes = append(input.Votes, issuance.Vote{Address: [20]byte(v.Address), Power: v.VotingPower, Flag: sig.BlockIDFlag})
	}
	return input, nil
}
