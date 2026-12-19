package main

import (
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"time"

	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

const maxFollowBlocks = 128

var (
	errFollow      = errors.New("live discovery requires --follow and a pinned snapshot")
	errFollowLag   = errors.New("live index more than 128 blocks behind, reopen with a newer pinned snapshot")
	errFollowState = errors.New("inconsistent live owner index, reopen the wallet")
)

type blockPeer interface {
	upstream
	Block(context.Context, *int64) (*ctypes.ResultBlock, error)
}

// Requests are serialized by wallet.execute. The active index shares
// immutable owner balances with historical discovery. A verified prefix
// can advance head. Only a complete durable checkpoint can become active.
type liveIndex struct {
	replay  *qledger.Follower
	active  ownerIndex
	head    *types.SignedHeader
	pending map[utxo.Hash]map[utxo.Outpoint]ownedCoin
	broken  bool
}

func newLiveIndex(base *ownerIndex, replay *qledger.Follower) *liveIndex {
	idx := *base
	idx.owners = maps.Clone(base.owners)
	idx.liveBase = base.signed.Height - 1
	return &liveIndex{replay: replay, active: idx, head: base.signed,
		pending: make(map[utxo.Hash]map[utxo.Outpoint]ownedCoin)}
}

// Copy only a touched owner's outputs and only once per publication.
func (f *liveIndex) stage(edits []qledger.CoinChange) error {
	for _, edit := range edits {
		key := edit.Coin.Owner
		coins := f.pending[key]
		if coins == nil {
			coins = make(map[utxo.Outpoint]ownedCoin)
			if b := f.active.owners[key]; b != nil {
				for _, c := range b.outputs {
					coins[c.point] = c
				}
			}
			f.pending[key] = coins
		}
		c := ownedCoin{edit.Point, edit.Coin.Value, edit.Coin.First}
		old, exists := coins[c.point]
		if exists != edit.Spent || (exists && old != c) {
			f.broken = true
			return errFollowState
		}
		if edit.Spent {
			delete(coins, c.point)
		} else {
			coins[c.point] = c
		}
	}
	return nil
}

func (f *liveIndex) prepare() (map[utxo.Hash]*ownerBalance, error) {
	changes := make(map[utxo.Hash]*ownerBalance, len(f.pending))
	for key, coins := range f.pending {
		b := &ownerBalance{outputs: make([]ownedCoin, 0, len(coins))}
		for _, c := range coins {
			if err := b.add(c); err != nil {
				f.broken = true
				return nil, errFollowState
			}
		}
		b.sort()
		changes[key] = b
	}
	return changes, nil
}

// Activate exactly one complete, durable checkpoint. The wallet lock
// excludes all readers while these owner entries change.
func (f *liveIndex) activate(signed *types.SignedHeader, changes map[utxo.Hash]*ownerBalance) {
	for key, b := range changes {
		if len(b.outputs) == 0 {
			delete(f.active.owners, key)
		} else {
			f.active.owners[key] = b
		}
	}
	f.active.signed = signed
	clear(f.pending)
}

func (req request) pinnedPage() bool {
	return req.Cursor != "" || req.AtSuccessor != ""
}

func (w *wallet) followTarget(ctx context.Context, req request, minimum int64) (*types.SignedHeader, error) {
	f := w.follow
	target := w.last
	if req.pinnedPage() {
		// Continue at the current persisted checkpoint, even after reopen.
		if req.AtSuccessor != "" {
			if _, err := parseHash(req.AtSuccessor); err != nil {
				return nil, err
			}
		}
		if target == nil || (req.AtSuccessor != "" && req.AtSuccessor != hex.EncodeToString(target.Commit.BlockID.Hash)) {
			return nil, errStale
		}
	} else {
		r, err := w.peer.Commit(ctx, nil)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil || r == nil || r.Header == nil || w.light.VerifyHeader(r.Height, &r.SignedHeader) != nil {
			return nil, errUnavailable
		}
		target = &r.SignedHeader
	}
	if fresh(w.last, target, minimum, time.Now()) != nil || target.Height < f.active.signed.Height || !w.consistentWithIndex(target) {
		return nil, errStale
	}
	if target.Height-f.active.signed.Height > maxFollowBlocks {
		return nil, errFollowLag
	}
	return target, nil
}

func (w *wallet) catchUp(ctx context.Context, target *types.SignedHeader) error {
	f := w.follow
	peer, ok := w.peer.(blockPeer)
	if !ok {
		return errUnavailable
	}
	if target.Height < f.head.Height {
		return errStale
	}
	for f.head.Height < target.Height {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Reconstruct the saved checkpoint before crossing it. It may
		// come from a previous process or another light method. If a
		// later block is unavailable its pinned pages must stay usable.
		if w.last != nil && f.head.Height == w.last.Height && f.active.signed.Height < w.last.Height {
			if !consistent(f.head, w.last) {
				return errStale
			}
			changes, err := f.prepare()
			if err != nil {
				return err
			}
			f.activate(w.last, changes)
		}
		h := f.head.Height
		r, err := peer.Block(context.WithValue(ctx, blockKey{}, true), &h)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || r == nil || r.Block == nil || !r.BlockID.Equals(f.head.Commit.BlockID) {
			return errUnavailable
		}
		next := target
		if h+1 != target.Height {
			n := h + 1
			c, err := peer.Commit(ctx, &n)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || c == nil || c.Header == nil || c.Commit == nil {
				return errUnavailable
			}
			next = &c.SignedHeader
		}
		if (w.last != nil && !consistent(w.last, next)) || !consistent(target, next) {
			return errStale
		}
		changes, err := f.replay.Advance(ctx, r.Block, next)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, qledger.ErrFollowCapacity) {
				return qledger.ErrFollowCapacity
			}
			return errUnavailable
		}
		if err := f.stage(changes); err != nil {
			return err
		}
		f.head = next
	}
	return nil
}

func (w *wallet) discoverLive(ctx context.Context, req request, minimum int64) (ownerPage, error) {
	owner, err := parseHash(req.Owner)
	if err != nil {
		return ownerPage{}, err
	}
	f := w.follow
	if f == nil {
		return ownerPage{}, errFollow
	}
	if f.broken {
		return ownerPage{}, errFollowState
	}
	target, err := w.followTarget(ctx, req, minimum)
	if err != nil {
		return ownerPage{}, err
	}
	// Check the requested page, including the continuation, before
	// touching either the durable checkpoint or the published index.
	view := f.active
	var changes map[utxo.Hash]*ownerBalance
	if target.Height != view.signed.Height {
		view.signed = target
		if _, err = view.cursorStart(owner, req.Cursor); err != nil {
			return ownerPage{}, err
		}
		if err = w.catchUp(ctx, target); err != nil {
			return ownerPage{}, err
		}
		changes, err = f.prepare()
		if err != nil {
			return ownerPage{}, err
		}
		if balance, changed := changes[owner]; changed {
			view.owners = map[utxo.Hash]*ownerBalance{owner: balance}
		}
	}
	page, err := view.discover(req, minimum)
	if err != nil {
		return ownerPage{}, err
	}
	if err = ctx.Err(); err != nil {
		return ownerPage{}, err
	}
	// A pinned page uses the exact checkpoint already on disk. A private
	// prefix beyond it cannot invalidate a still-fresh continuation.
	if !req.pinnedPage() {
		if err = w.publish(target, minimum); err != nil {
			return ownerPage{}, err
		}
	}
	if changes != nil {
		f.activate(target, changes)
	}
	if err = w.checkReply(ctx, target, minimum); err != nil {
		return ownerPage{}, err
	}
	return page, nil
}
