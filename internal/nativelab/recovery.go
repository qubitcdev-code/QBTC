package nativelab

import (
	"bytes"
	"reflect"

	abci "github.com/cometbft/cometbft/abci/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

// CheckInterruptedBlock runs before handshake when the block store is one
// decision ahead of consensus. The caller must keep the engine offline and
// pass the same stores and state to handshake. No test marker is required.
func (a *Application) CheckInterruptedBlock(chain sm.State, history sm.Store, blocks *store.BlockStore, executor *sm.BlockExecutor) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.store
	s.mu.Lock()
	defer s.mu.Unlock()
	h := blocks.Height()
	tip := s.durable
	if a.fatal != nil || s.failure != nil || a.pending != 0 || s.pending != nil || tip.state == nil || h < 1 || chain.LastBlockHeight != h-1 || (tip.state.height != h && tip.state.height != h-1) {
		return errStore
	}
	genesis, err := sm.MakeGenesisState(a.doc)
	if err != nil {
		return err
	}
	trusted := genesis.Validators
	if chain.InitialHeight != genesis.InitialHeight || chain.ChainID != genesis.ChainID ||
		chain.Version.Consensus.App != AppVersion || !reflect.DeepEqual(chain.ConsensusParams, genesis.ConsensusParams) ||
		chain.Validators == nil || !bytes.Equal(chain.Validators.Hash(), trusted.Hash()) ||
		chain.NextValidators == nil || !bytes.Equal(chain.NextValidators.Hash(), trusted.Hash()) {
		return errStore
	}
	last := chain.LastValidators
	if h > 1 {
		if last == nil || !bytes.Equal(last.Hash(), trusted.Hash()) {
			return errStore
		}
		// Handshake builds the request from the historical validator index.
		last, err = history.LoadValidators(h - 1)
		if err != nil || last == nil || !bytes.Equal(last.Hash(), trusted.Hash()) {
			return errStore
		}
	}
	meta, commit := blocks.LoadBlockMeta(h), blocks.LoadSeenCommit(h)
	if meta == nil || commit == nil || !meta.BlockID.Equals(commit.BlockID) {
		return errStore
	}
	b := blocks.LoadBlock(h)
	if b == nil || !b.LastBlockID.Equals(chain.LastBlockID) || !bytes.Equal(b.AppHash, chain.AppHash) ||
		!bytes.Equal(b.LastResultsHash, chain.LastResultsHash) || !bytes.Equal(meta.Header.Hash(), b.Hash()) {
		return errStore
	}
	v := finality.Verifier{ChainID: a.doc.ChainID, AppVersion: AppVersion, Validators: trusted}
	if err := v.VerifyBlock(h, &types.SignedHeader{Header: &b.Header, Commit: commit}, b); err != nil {
		return err
	}
	if err := executor.ValidateBlock(chain, b); err != nil {
		return err
	}
	if tip.state.height == h-1 {
		hash := tip.state.AppHash()
		if !bytes.Equal(hash[:], b.AppHash) || !bytes.Equal(chain.AppHash, b.AppHash) {
			return errStore
		}
		return nil
	}
	req := &abci.RequestFinalizeBlock{
		Txs: b.Txs.ToSliceOfBytes(), Hash: b.Hash(), Time: b.Time, Height: h,
		DecidedLastCommit:  sm.BuildLastCommitInfo(b, last, genesis.InitialHeight),
		NextValidatorsHash: b.NextValidatorsHash, ProposerAddress: b.ProposerAddress, Misbehavior: b.Evidence.Evidence.ToABCI(),
	}
	raw, err := req.Marshal()
	if err != nil || !bytes.Equal(raw, tip.request) {
		return errStore
	}
	saved, err := history.LoadLastFinalizeBlockResponse(h)
	if err != nil || !matchesResponse(saved, tip.response) {
		return errStore
	}
	indexed, err := history.LoadFinalizeBlockResponse(h)
	if err != nil || !matchesResponse(indexed, tip.response) {
		return errStore
	}
	return nil
}

func matchesResponse(response *abci.ResponseFinalizeBlock, want []byte) bool {
	if response == nil {
		return false
	}
	raw, err := response.Marshal()
	return err == nil && bytes.Equal(raw, want)
}
