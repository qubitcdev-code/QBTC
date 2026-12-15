package qledger

import (
	"bytes"
	"context"
	"errors"

	abci "github.com/cometbft/cometbft/abci/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

var decisions = []byte("QNR2/abci/1")

// Bind the exact ABCI request (including metadata absent from Block) to
// the execution journal. The index is local replay data outside AppHash.
func fingerprint(req utxo.Hash, row []byte) []byte {
	sum := digest("decision", req[:], row)
	return append(req[:], sum[:]...)
}

func (a *Application) loadIndex(tx *bolt.Tx) error {
	j := tx.Bucket(journal)
	a.genesis = utxo.Hash(j.Get(heightKey(0))[:32])
	idx := tx.Bucket(decisions)
	if idx == nil {
		if a.store.tip.state.height != 0 {
			return errStore
		}
		return nil
	}
	a.initialized = true
	var expected int64
	err := idx.ForEach(func(key, data []byte) error {
		if !bytes.Equal(key, heightKey(expected)) {
			return errStore
		}
		if expected == 0 {
			if !bytes.Equal(data, a.genesis[:]) {
				return errStore
			}
		} else {
			row := j.Get(key)
			if len(row) < 64 || len(data) != 64 || !bytes.Equal(data, fingerprint(utxo.Hash(data[:32]), row)) {
				return errStore
			}
		}
		expected++
		return nil
	})
	if err != nil || expected-1 != a.store.tip.state.height {
		return errStore
	}
	return nil
}

func response(root utxo.Hash, n int) *abci.ResponseFinalizeBlock {
	out := &abci.ResponseFinalizeBlock{AppHash: root[:]}
	for range n {
		out.TxResults = append(out.TxResults, &abci.ExecTxResult{})
	}
	return out
}

type preview struct {
	request utxo.Hash
	next    checkpoint
	changes map[string][]byte
	row     []byte
}

// CheckDecision compares a host-authenticated historical decision without
// changing pending or published state. Used by startup and offline checks.
func (a *Application) CheckDecision(r *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	var out *abci.ResponseFinalizeBlock
	err := a.view(func(tx *bolt.Tx, s State) error {
		if r == nil || r.Height < 1 || r.Height > s.height {
			return utxo.ErrHeight
		}
		raw, err := r.Marshal()
		if err != nil {
			return err
		}
		root, err := checkedRoot(tx, r.Height, digest("request", raw))
		if err != nil {
			return err
		}
		out = response(root, len(r.Txs))
		return nil
	})
	return out, err
}

func checkedRoot(tx *bolt.Tx, height int64, req utxo.Hash) (utxo.Hash, error) {
	key := heightKey(height)
	row := tx.Bucket(journal).Get(key)
	idx := tx.Bucket(decisions)
	if len(row) < 64 || idx == nil {
		return utxo.Hash{}, errStore
	}
	if !bytes.Equal(idx.Get(key), fingerprint(req, row)) {
		return utxo.Hash{}, utxo.ErrConflictingBlock
	}
	return utxo.Hash(row[:32]), nil
}

func (a *Application) FinalizeBlock(_ context.Context, r *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if !a.initialized {
		return nil, a.halt(utxo.ErrUninitialized)
	}
	b, err := a.block(r)
	if err != nil {
		return nil, a.halt(err)
	}
	raw, err := r.Marshal()
	if err != nil {
		return nil, a.halt(err)
	}
	req := digest("request", raw)
	if p := a.pending; p != nil {
		if p.request != req {
			return nil, a.halt(utxo.ErrConflictingBlock)
		}
		return response(p.next.root, len(r.Txs)), nil
	}
	s := a.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if b.Height <= s.tip.state.height {
		var root utxo.Hash
		err = s.db.View(func(tx *bolt.Tx) error {
			if err := s.pinned(tx); err != nil {
				return err
			}
			var err error
			root, err = checkedRoot(tx, b.Height, req)
			return err
		})
		if err != nil {
			return nil, a.halt(err)
		}
		return response(root, len(b.Transactions)), nil
	}
	// Execute once. The staged values and encoded journal row own their
	// bytes, independent of the request, response and rollback transaction.
	inputs, err := encodeBlock(b)
	if err != nil {
		return nil, a.halt(err)
	}
	tx, err := s.db.Begin(true)
	if err != nil {
		return nil, a.halt(err)
	}
	defer tx.Rollback()
	if err := s.pinned(tx); err != nil {
		return nil, a.halt(err)
	}
	st, changes, err := s.tip.state.execute(tx, b)
	if err != nil {
		return nil, a.halt(err)
	}
	root, err := qtree.Apply(tx, changes)
	if err != nil {
		return nil, a.halt(err)
	}
	row, chain := record(s.tip.chain, root, b.Height, inputs)
	a.pending = &preview{request: req, next: checkpoint{st, root, chain, digest("row", row)}, changes: changes, row: row}
	return response(root, len(b.Transactions)), nil
}

func (a *Application) Commit(context.Context, *abci.RequestCommit) (*abci.ResponseCommit, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if !a.initialized {
		return nil, utxo.ErrUninitialized
	}
	p := a.pending
	if p == nil {
		return &abci.ResponseCommit{}, nil
	}
	s := a.store
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.db.Update(func(tx *bolt.Tx) error {
		if err := s.pinned(tx); err != nil {
			return err
		}
		h := p.next.state.height
		idx := tx.Bucket(decisions)
		if idx == nil || s.tip.state.height+1 != h || idx.Get(heightKey(h)) != nil {
			return errStore
		}
		root, err := qtree.Apply(tx, p.changes)
		if err != nil {
			return err
		}
		if root != p.next.root {
			return errStore
		}
		if err := tx.Bucket(journal).Put(heightKey(h), p.row); err != nil {
			return err
		}
		return idx.Put(heightKey(h), fingerprint(p.request, p.row))
	})
	if err != nil {
		s.failure = errors.Join(utxo.ErrCommitUncertain, err)
		return nil, a.halt(s.failure)
	}
	s.tip = p.next
	a.pending = nil
	return &abci.ResponseCommit{}, nil
}
