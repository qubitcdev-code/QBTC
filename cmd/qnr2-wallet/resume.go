package main

import (
	"context"
	"errors"
	"time"
)

const (
	maxResumeBlocks = 512
	resumeTimeout   = 60 * time.Second
)

var errResumeLimit = errors.New("saved index exceeds the startup budget, increase it or open normally with a newer pinned snapshot")

// The supplied portable file has its own pin. The wallet database
// identifies the original historical successor by its signed block ID.
// Do not call installIndex here, even on a first use of the option.
func (w *wallet) matchSavedBase(idx *ownerIndex) error {
	if w.ownerAnchor == nil || w.last == nil {
		return errCheckpoint
	}
	base := idx.signed
	if base.Height != w.ownerAnchor.Height || !consistent(base, w.ownerAnchor) ||
		w.light.VerifyHeader(base.Height, base) != nil ||
		w.last.Height < base.Height || !consistent(base, w.last) ||
		w.last.Time.After(time.Now().Add(5*time.Second)) {
		return errStale
	}
	w.index = idx
	return nil
}

// Only run on a newly opened gateway, before accepting any requests.
// Replay can reach an expired signed header. Later live requests must
// still check the original time and cannot advance by more than 128 blocks.
func (w *wallet) resumeIndex(ctx context.Context, budget int64) error {
	ctx, cancel := context.WithTimeout(ctx, resumeTimeout)
	defer cancel()
	f, target := w.follow, w.last
	if f == nil || target == nil || budget < 1 || budget > maxResumeBlocks {
		return errCheckpoint
	}
	// A failed attempt may leave a checked private prefix. Reopen from
	// the pinned file for any retry, even after the last block arrived.
	if f.broken || len(f.pending) != 0 || f.head != w.index.signed || f.active.signed != w.index.signed {
		return errFollowState
	}
	gap := target.Height - w.index.signed.Height
	if gap < 0 || !w.consistentWithIndex(target) {
		return errStale
	}
	if gap > budget {
		return errResumeLimit
	}
	if gap == 0 {
		return ctx.Err()
	}
	if err := w.catchUp(ctx, target); err != nil {
		return err
	}
	if f.head.Height != target.Height || !consistent(f.head, target) {
		return errStale
	}
	changes, err := f.prepare()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f.activate(target, changes)
	return nil
}
