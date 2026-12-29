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
	j, err := journalFor(tx)
	if err != nil {
		return err
	}
	initial, err := j.read(0)
	if err != nil {
		return err
	}
	a.genesis = utxo.Hash(initial[:32])
	// Store recovery has already validated every decision. Only a
	// genesis store may become an application without an index.
	if !a.store.hasDecisions && a.store.tip.state.height != 0 {
		return errStore
	}
	a.initialized = a.store.hasDecisions
	return nil
}

// Walk the decision index and journal in lockstep so recovery validates
// every key and fingerprint without reading or decoding any row twice.
func decisionCursor(tx *bolt.Tx, genesis []byte, required bool) (*bolt.Cursor, error) {
	idx := tx.Bucket(decisions)
	if idx == nil {
		if required {
			return nil, errStore
		}
		return nil, nil
	}
	cursor := idx.Cursor()
	k, v := cursor.First()
	if len(genesis) != 96 || !bytes.Equal(k, heightKey(0)) || !bytes.Equal(v, genesis[:32]) {
		return nil, errStore
	}
	return cursor, nil
}

func nextDecision(cursor *bolt.Cursor, key, row []byte) error {
	k, v := cursor.Next()
	if !bytes.Equal(k, key) || len(v) != 64 || !bytes.Equal(v, fingerprint(utxo.Hash(v[:32]), row)) {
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
	decision [64]byte
	next     checkpoint
	changes  map[string][]byte
	plan     *qtree.Prepared
}

// CheckDecision compares a host-authenticated historical decision without
// changing pending or published state. Used by startup and offline checks.
func (a *Application) CheckDecision(r *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	var out *abci.ResponseFinalizeBlock
	err := a.view(func(tx *bolt.Tx, s State) error {
		if r == nil || r.Height < 1 || r.Height < a.store.base || r.Height > s.height {
			return utxo.ErrHeight
		}
		b, err := a.block(r)
		if err != nil {
			return err
		}
		raw, err := r.Marshal()
		if err != nil {
			return err
		}
		root, err := checkedRoot(tx, b, digest("request", raw))
		if err != nil {
			return err
		}
		out = response(root, len(r.Txs))
		return nil
	})
	return out, err
}

func checkedRoot(tx *bolt.Tx, b Block, req utxo.Hash) (utxo.Hash, error) {
	key := heightKey(b.Height)
	j, err := journalFor(tx)
	if err != nil {
		return utxo.Hash{}, err
	}
	row, err := j.read(b.Height)
	idx := tx.Bucket(decisions)
	if err != nil || idx == nil {
		return utxo.Hash{}, errStore
	}
	if !bytes.Equal(idx.Get(key), fingerprint(req, row)) {
		return utxo.Hash{}, utxo.ErrConflictingBlock
	}
	// A digest binds the request to a row but does not establish that
	// the row's execution inputs were derived from that request.
	inputs, err := encodeBlock(b)
	if err != nil || !bytes.Equal(inputs, row[64:]) {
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
		if utxo.Hash(p.decision[:32]) != req {
			return nil, a.halt(utxo.ErrConflictingBlock)
		}
		return response(p.next.root, len(r.Txs)), nil
	}
	s := a.store
	// Finalization owns the private preview under a.mu. The published
	// checkpoint stays read-only until Commit takes the write lock.
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.base > 0 && b.Height == s.base+1 && matchSuccessor(s.certificate, b) != nil {
		return nil, a.halt(errSnapshot)
	}
	if b.Height <= s.tip.state.height {
		if b.Height < s.base {
			return nil, a.halt(utxo.ErrHeight)
		}
		var root utxo.Hash
		err = s.db.View(func(tx *bolt.Tx) error {
			if err := s.pinned(tx); err != nil {
				return err
			}
			var err error
			root, err = checkedRoot(tx, b, req)
			return err
		})
		if err != nil {
			return nil, a.halt(err)
		}
		return response(root, len(b.Transactions)), nil
	}
	// Execute once. The staged values and encoded journal row own their
	// bytes, independent of the request, response and read transaction.
	row, err := encodeBlockRow(b)
	if err != nil {
		return nil, a.halt(err)
	}
	tx, err := s.db.Begin(false)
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
	root, plan, err := s.tip.state.index.Prepare(tx, changes)
	if err != nil {
		return nil, a.halt(err)
	}
	chain := sealRecord(row, s.tip.chain, root, b.Height)
	next := checkpoint{state: st, root: root, chain: chain, row: row}
	if s.packed {
		next.encoded, err = packRow(row)
		if err != nil {
			return nil, a.halt(err)
		}
	}
	a.pending = &preview{decision: [64]byte(fingerprint(req, row)), next: next, changes: changes, plan: plan}
	return response(root, len(b.Transactions)), nil
}

func (a *Application) Commit(context.Context, *abci.RequestCommit) (*abci.ResponseCommit, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	// Close can discard a preview. Only an open application may
	// acknowledge a duplicate commit without a pending execution.
	if a.Closed() {
		return nil, bolt.ErrDatabaseNotOpen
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
		key := heightKey(h)
		idx := tx.Bucket(decisions)
		if idx == nil || s.tip.state.height+1 != h || idx.Get(key) != nil {
			return errStore
		}
		root, err := s.tip.state.index.ApplyPrepared(tx, p.changes, p.plan)
		if err != nil {
			return err
		}
		if root != p.next.root {
			return errStore
		}
		if err := p.next.writePrepared(tx); err != nil {
			return err
		}
		if s.packed && s.tip.state.index != nil {
			// Heights only increase. Keep the left page full on splits.
			idx.FillPercent = 1
		}
		return idx.Put(key, p.decision[:])
	})
	if err != nil {
		s.failure = errors.Join(utxo.ErrCommitUncertain, err)
		return nil, a.halt(s.failure)
	}
	s.tip = p.next
	a.pending = nil
	return &abci.ResponseCommit{}, nil
}
