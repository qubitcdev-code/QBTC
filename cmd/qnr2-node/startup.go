package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	db "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/log"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

func startupDB(dir, name string) (*db.GoLevelDB, error) {
	d, err := db.NewGoLevelDBWithOpts(name, dir, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return d, err
}

var errStore = errors.New("mismatched QNR2 application and engine stores")

// checkStartup checks the offline engine after CheckExactStoredGenesis and
// before handshake. Opening the application already replayed its journal.
func checkStartup(a *qledger.Application, doc *types.GenesisDoc, dir string) (err error) {
	// Some CometBFT block store readers panic on malformed persisted records.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: reading engine stores: %v", errStore, p)
		}
	}()
	tip, root := a.Store().Tip()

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
		if height != 0 || tip.Height() != 0 {
			return errStore
		}
		return nil
	}
	h := chain.LastBlockHeight
	if h < 0 || height < h || height-h > 1 || tip.Height() < h || tip.Height() > height || chain.ChainID != doc.ChainID || chain.InitialHeight != 1 || (h > 0 && chain.Version.Consensus.App != qledger.AppVersion) {
		return errStore
	}
	genesis, err := sm.MakeGenesisState(doc)
	if err != nil {
		return err
	}
	set := genesis.Validators
	if h == 0 {
		// The engine persists its initial state before InitChain, then replaces
		// the empty root with the application's genesis commitment.
		if height == 0 && genesis.Equals(chain) {
			return nil
		}
		info, err := a.Info(context.Background(), &abci.RequestInfo{})
		if err != nil || len(info.LastBlockAppHash) != 32 {
			return errStore
		}
		hash := a.GenesisRoot()
		genesis.AppHash = hash[:]
		genesis.LastResultsHash = sm.TxResultsHash(nil)
		genesis.Version.Consensus.App = qledger.AppVersion
		if !genesis.Equals(chain) {
			return errStore
		}
	} else {
		indexed, err := history.LoadValidators(h)
		if err != nil || indexed == nil || chain.LastValidators == nil || !bytes.Equal(indexed.Hash(), set.Hash()) || !bytes.Equal(chain.LastValidators.Hash(), set.Hash()) {
			return errStore
		}
	}
	if tip.Height() == h && !bytes.Equal(root[:], chain.AppHash) {
		return errStore
	}
	if height == 0 {
		return nil
	}
	b, commit, meta := blocks.LoadBlock(height), blocks.LoadSeenCommit(height), blocks.LoadBlockMeta(height)
	if b == nil || commit == nil || meta == nil || !commit.BlockID.Equals(meta.BlockID) || !bytes.Equal(meta.Header.Hash(), b.Hash()) || chain.Version.Consensus != b.Version {
		return errStore
	}
	verifier := finality.Verifier{ChainID: doc.ChainID, AppVersion: qledger.AppVersion, Validators: set}
	if err := verifier.VerifyBlock(height, &types.SignedHeader{Header: &b.Header, Commit: commit}, b); err != nil {
		return err
	}
	if !validSlots(set, commit) {
		return errStore
	}
	if err := verifyPrevious(doc.ChainID, set, b); err != nil {
		return err
	}

	if height > h {
		// The decided block may have reached disk before the application or
		// after its commit but before the engine saved its matching state.
		executor := sm.NewBlockExecutor(history, log.NewNopLogger(), nil, nil, sm.EmptyEvidencePool{}, blocks)
		if err := executor.ValidateBlock(chain, b); err != nil {
			return err
		}
		if tip.Height() == h {
			return nil
		}
	} else if !chain.LastBlockID.Equals(commit.BlockID) || !chain.LastBlockTime.Equal(b.Time) {
		return errStore
	}

	req := decisionRequest(b, set)
	expected, err := a.CheckDecision(req)
	if err != nil {
		return err
	}
	if expected == nil || !bytes.Equal(expected.AppHash, root[:]) {
		return errStore
	}
	if height == h && !bytes.Equal(sm.TxResultsHash(expected.TxResults), chain.LastResultsHash) {
		return errStore
	}
	saved, err := history.LoadLastFinalizeBlockResponse(height)
	if err != nil || !proto.Equal(saved, expected) {
		return errStore
	}
	indexed, err := history.LoadFinalizeBlockResponse(height)
	if err != nil || !proto.Equal(indexed, expected) {
		return errStore
	}
	return nil
}

func validSlots(set *types.ValidatorSet, commit *types.Commit) bool {
	if commit == nil || commit.Round < 0 || len(commit.Signatures) != set.Size() {
		return false
	}
	for i, sig := range commit.Signatures {
		if sig.ValidateBasic() != nil || (sig.BlockIDFlag != types.BlockIDFlagAbsent && !bytes.Equal(sig.ValidatorAddress, set.Validators[i].Address)) {
			return false
		}
	}
	return true
}

func decisionRequest(b *types.Block, set *types.ValidatorSet) *abci.RequestFinalizeBlock {
	return &abci.RequestFinalizeBlock{
		Hash: b.Hash(), Height: b.Height, Time: b.Time, Txs: b.Txs.ToSliceOfBytes(),
		NextValidatorsHash: b.NextValidatorsHash, ProposerAddress: b.ProposerAddress,
		Misbehavior:       b.Evidence.Evidence.ToABCI(),
		DecidedLastCommit: sm.BuildLastCommitInfo(b, set, 1),
	}
}

func verifyPrevious(chain string, set *types.ValidatorSet, b *types.Block) error {
	if b.LastCommit == nil {
		return errStore
	}
	if b.Height == 1 {
		if len(b.LastCommit.Signatures) != 0 || b.LastCommit.Height != 0 || b.LastCommit.Round != 0 || !b.LastCommit.BlockID.IsZero() {
			return errStore
		}
		return nil
	}
	if !validSlots(set, b.LastCommit) {
		return errStore
	}
	return set.VerifyCommit(chain, b.LastBlockID, b.Height-1, b.LastCommit)
}
