package nativelab

import (
	"bytes"
	"errors"
	"fmt"
	"os"

	db "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/log"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

func startupDB(dir, name string) (*db.GoLevelDB, error) {
	d, err := db.NewGoLevelDBWithOpts(name, dir, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return d, err
}

// CheckStartup checks the offline engine after CheckExactStoredGenesis and
// before handshake. Opening the application already replayed its journal.
func (a *Application) CheckStartup(dir string) (err error) {
	// Some CometBFT block store readers panic on malformed persisted records.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: reading engine stores: %v", errStore, p)
		}
	}()
	a.mu.Lock()
	s := a.store
	s.mu.Lock()
	tip := s.durable
	ready := a.fatal == nil && a.pending == 0 && s.failure == nil && s.pending == nil
	s.mu.Unlock()
	a.mu.Unlock()
	if !ready {
		return errStore
	}

	stateDB, err := startupDB(dir, "state")
	if err != nil {
		return err
	}
	var history sm.Store
	var chain sm.State
	if stateDB != nil {
		defer stateDB.Close()
		history = sm.NewStore(stateDB, sm.StoreOptions{})
		chain, err = history.Load()
		if err != nil {
			return err
		}
	}
	blockDB, err := startupDB(dir, "blockstore")
	if err != nil {
		return err
	}
	var blocks *store.BlockStore
	var height int64
	if blockDB != nil {
		defer blockDB.Close()
		blocks = store.NewBlockStore(blockDB)
		height = blocks.Height()
		if height == 0 {
			// Missing height metadata must not hide existing blocks.
			it, err := blockDB.Iterator(nil, nil)
			if err != nil {
				return err
			}
			defer it.Close()
			if it.Valid() {
				return errStore
			}
			if err := it.Error(); err != nil {
				return err
			}
		}
	}
	if height == 0 && stateDB != nil {
		// A bootstrap cannot have produced any FinalizeBlock response.
		present, err := stateDB.Has([]byte("lastABCIResponseKey"))
		if err != nil {
			return err
		}
		if present {
			return errStore
		}
		it, err := db.IteratePrefix(stateDB, []byte("abciResponsesKey:"))
		if err != nil {
			return err
		}
		defer it.Close()
		if it.Valid() {
			return errStore
		}
		if err := it.Error(); err != nil {
			return err
		}
	}
	if chain.IsEmpty() {
		// InitChain may have committed before the first engine state write.
		if height != 0 || (tip.state != nil && tip.state.height != 0) {
			return errStore
		}
		return nil
	}
	if chain.LastBlockHeight < 0 || height < chain.LastBlockHeight || height-chain.LastBlockHeight > 1 ||
		chain.ChainID != a.doc.ChainID || chain.InitialHeight != 1 {
		return errStore
	}
	if height > chain.LastBlockHeight {
		executor := sm.NewBlockExecutor(history, log.NewNopLogger(), nil, nil, sm.EmptyEvidencePool{}, blocks)
		return a.CheckInterruptedBlock(chain, history, blocks, executor)
	}
	if height == 0 {
		genesis, err := sm.MakeGenesisState(a.doc)
		if err != nil {
			return err
		}
		if tip.state != nil && tip.state.height != 0 {
			return errStore
		}
		if genesis.Equals(chain) {
			return nil
		}
		if tip.state == nil {
			return errStore
		}
		hash := tip.state.AppHash()
		genesis.Version.Consensus.App = AppVersion
		genesis.AppHash = hash[:]
		genesis.LastResultsHash = sm.TxResultsHash(nil)
		if !genesis.Equals(chain) {
			return errStore
		}
		return nil
	}
	if tip.state == nil || tip.state.height != height || chain.Version.Consensus.App != AppVersion {
		return errStore
	}
	hash := tip.state.AppHash()
	if !bytes.Equal(hash[:], chain.AppHash) || !bytes.Equal(tip.state.block[:], chain.LastBlockID.Hash) || !chain.LastBlockTime.Equal(tip.state.at) {
		return errStore
	}
	return a.checkSyncedTip(chain, history, blocks, tip)
}

func (a *Application) checkSyncedTip(chain sm.State, history sm.Store, blocks *store.BlockStore, tip checkpoint) error {
	h := chain.LastBlockHeight
	genesis, err := sm.MakeGenesisState(a.doc)
	if err != nil {
		return err
	}
	set := genesis.Validators
	// CometBFT reads this historical index to build the next request.
	indexedSet, err := history.LoadValidators(h)
	if err != nil || indexedSet == nil || !bytes.Equal(indexedSet.Hash(), set.Hash()) {
		return errStore
	}
	b, commit, meta := blocks.LoadBlock(h), blocks.LoadSeenCommit(h), blocks.LoadBlockMeta(h)
	if b == nil || commit == nil || meta == nil || chain.Version.Consensus != b.Version ||
		!chain.LastBlockID.Equals(commit.BlockID) || !chain.LastBlockID.Equals(meta.BlockID) ||
		!bytes.Equal(meta.Header.Hash(), chain.LastBlockID.Hash) ||
		chain.LastValidators == nil || !bytes.Equal(chain.LastValidators.Hash(), set.Hash()) {
		return errStore
	}
	verifier := finality.Verifier{ChainID: a.doc.ChainID, AppVersion: AppVersion, Validators: set}
	if err := verifier.VerifyBlock(h, &types.SignedHeader{Header: &b.Header, Commit: commit}, b); err != nil {
		return err
	}
	if err := checkSlots(set, commit); err != nil {
		return err
	}
	if h > 1 {
		if err := checkSlots(set, b.LastCommit); err != nil {
			return err
		}
		if err := set.VerifyCommit(chain.ChainID, b.LastBlockID, h-1, b.LastCommit); err != nil {
			return err
		}
	} else if len(b.LastCommit.Signatures) != 0 {
		return errStore
	}
	req := abci.RequestFinalizeBlock{
		Hash: b.Hash(), Height: h, Time: b.Time, Txs: b.Txs.ToSliceOfBytes(),
		NextValidatorsHash: b.NextValidatorsHash, ProposerAddress: b.ProposerAddress,
		Misbehavior:       b.Evidence.Evidence.ToABCI(),
		DecidedLastCommit: sm.BuildLastCommitInfo(b, set, genesis.InitialHeight),
	}
	raw, err := req.Marshal()
	if err != nil || !bytes.Equal(raw, tip.request) {
		return errStore
	}
	saved, err := history.LoadLastFinalizeBlockResponse(h)
	if err != nil || !matchesResponse(saved, tip.response) || !bytes.Equal(sm.TxResultsHash(saved.TxResults), chain.LastResultsHash) {
		return errStore
	}
	indexed, err := history.LoadFinalizeBlockResponse(h)
	if err != nil || !matchesResponse(indexed, tip.response) {
		return errStore
	}
	return nil
}
