package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	abci "github.com/cometbft/cometbft/abci/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

// verifyTail requires an aligned offline engine. Never use the ordinary
// startup allowance for a pending block as authority to restore a snapshot.
func (h *nodeHome) verifyTail(ctx context.Context, a *qledger.Application, base int64, restore bool) (*types.SignedHeader, error) {
	return h.checkTail(ctx, a, base, restore, nil)
}

// Keep the exact engine certificate at each height, including the seen
// commit at the tip. Collected headers are usable only after full success.
func (h *nodeHome) checkTail(ctx context.Context, a *qledger.Application, base int64, restore bool, collect func(*types.SignedHeader)) (successor *types.SignedHeader, err error) {
	defer func() {
		if p := recover(); p != nil {
			successor = nil
			err = fmt.Errorf("%w: reading snapshot tail: %v", errStore, p)
		}
	}()
	dir := h.config.DBDir()
	sd, err := startupDB(dir, "state")
	if err != nil {
		return nil, err
	}
	if sd == nil {
		return nil, errStore
	}
	defer sd.Close()
	history := sm.NewStore(sd, sm.StoreOptions{})
	chain, err := history.Load()
	if err != nil {
		return nil, err
	}
	bd, err := startupDB(dir, "blockstore")
	if err != nil {
		return nil, err
	}
	if bd == nil {
		return nil, errStore
	}
	defer bd.Close()
	blocks := store.NewBlockStore(bd)
	end := chain.LastBlockHeight
	if chain.ChainID != h.doc.ChainID || base < 1 || base >= end || blocks.Base() < 1 || base < blocks.Base() || blocks.Height() != end || end-base >= historyWindow+pruneInterval {
		return nil, errors.New("expected a retained checkpoint one to 79 blocks behind a stable local tip")
	}
	tip, _ := a.Store().Tip()
	if restore && tip.Height() != base || !restore && tip.Height() != end {
		return nil, errStore
	}
	genesis, err := sm.MakeGenesisState(h.doc)
	if err != nil {
		return nil, err
	}
	set := genesis.Validators
	verifier := finality.Verifier{ChainID: h.doc.ChainID, AppVersion: qledger.AppVersion, Validators: set}
	light, err := qledger.NewLight(h.manifest)
	if err != nil {
		return nil, err
	}
	var prev *types.Block
	var prior *abci.ResponseFinalizeBlock
	for n := base; ; n++ {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		b := blocks.LoadBlock(n)
		var commit *types.Commit
		if n == end {
			commit = blocks.LoadSeenCommit(n)
		} else {
			commit = blocks.LoadBlockCommit(n)
		}
		if b == nil || b.Height != n || commit == nil {
			return nil, errStore
		}
		signed := &types.SignedHeader{Header: &b.Header, Commit: commit}
		if n == base {
			// The parent of the oldest retained block may have been pruned.
			// Bind the base block itself, then verify every following link.
			if err = light.VerifyHeader(n, signed); err != nil {
				return nil, err
			}
			if err = verifyPrevious(h.doc.ChainID, set, b); err != nil {
				return nil, err
			}
			if err = verifier.VerifyBlock(n, signed, b); err != nil {
				return nil, err
			}
		} else {
			if _, err = qledger.VerifyBlock(h.doc, prev, b, commit); err != nil {
				return nil, err
			}
			if !bytes.Equal(prior.AppHash, b.AppHash) || !bytes.Equal(sm.TxResultsHash(prior.TxResults), b.LastResultsHash) {
				return nil, errStore
			}
			if n == base+1 {
				successor = signed
				if restore {
					wanted := a.SnapshotSuccessor()
					if wanted == nil || !wanted.Commit.BlockID.Equals(commit.BlockID) || !bytes.Equal(wanted.Header.Hash(), b.Hash()) {
						return nil, errStore
					}
				}
			}
		}
		req := decisionRequest(b, set)
		if restore && n > base {
			prior, err = a.FinalizeBlock(ctx, req)
			if err == nil {
				_, err = a.Commit(ctx, &abci.RequestCommit{})
			}
		} else {
			prior, err = a.CheckDecision(req)
		}
		if err != nil {
			return nil, fmt.Errorf("checking execution %d: %w", n, err)
		}
		saved, e := history.LoadFinalizeBlockResponse(n)
		if e != nil || prior == nil || !proto.Equal(saved, prior) {
			return nil, fmt.Errorf("%w: ABCI response %d", errStore, n)
		}
		if collect != nil && n > base {
			// A pointer into b would retain the block's transaction slice.
			header := b.Header
			collect(&types.SignedHeader{Header: &header, Commit: commit})
		}
		if n == end {
			break
		}
		prev = b
	}
	return successor, nil
}
