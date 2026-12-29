package qledger

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"sync"
	"sync/atomic"

	abci "github.com/cometbft/cometbft/abci/types"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	bolt "go.etcd.io/bbolt"
)

// Application publishes QNR2 execution only at Commit. The local CometBFT
// host authenticates decisions before submitting them through ABCI.
type Application struct {
	abci.BaseApplication
	doc     *types.GenesisDoc
	store   *Store
	genesis utxo.Hash
	setHash []byte
	// Serialize consensus and lifecycle calls. CheckTx takes only the
	// store read lock and never inspects the pending block.
	mu          sync.Mutex
	initialized bool
	closed      atomic.Bool
	fatal       error
	failed      chan struct{}
	pending     *preview
	fair        bool
}

var _ abci.Application = (*Application)(nil)

func OpenApplication(path string, engineGenesis []byte) (*Application, error) {
	return openApplication(path, engineGenesis, utxo.Hash{})
}

func openApplication(path string, engineGenesis []byte, pin utxo.Hash) (*Application, error) {
	doc, manifest, err := ParseEngineGenesis(engineGenesis)
	if err != nil {
		return nil, err
	}
	s, err := openStore(path, manifest, pin, openOrCreate)
	if err != nil {
		return nil, err
	}
	var vals []*types.Validator
	for _, v := range doc.Validators {
		vals = append(vals, types.NewValidator(v.PubKey, v.Power))
	}
	a := &Application{doc: doc, store: s, setHash: types.NewValidatorSet(vals).Hash(), failed: make(chan struct{})}
	if err = s.db.View(a.loadIndex); err != nil {
		s.Close()
		return nil, err
	}
	if s.packed && s.tip.state.index != nil {
		// Amortize the extra sync on file extension. Keep both commit
		// barriers and growth synchronization enabled.
		s.db.AllocSize = 32 << 20
	}
	return a, nil
}

// Store exposes the committed ledger for read-only inspection. The host
// must not apply blocks directly or close it independently.
func (a *Application) Store() *Store          { return a.store }
func (a *Application) GenesisRoot() utxo.Hash { return a.genesis }
func (a *Application) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed.Store(true)
	// A pending execution can hold the same derived index as the tip.
	a.pending = nil
	return a.store.Close()
}

// Closed lets the local mempool discard unpublished checks when Close has
// started. Do not wait for the consensus mutex on the admission path.
func (a *Application) Closed() bool            { return a.closed.Load() }
func (a *Application) Failed() <-chan struct{} { return a.failed }

// halt publishes the immutable first failure by closing failed. Readers
// holding a store lock must never acquire the application lock.
func (a *Application) Failure() error {
	select {
	case <-a.failed:
		return a.fatal
	default:
		return nil
	}
}

func (a *Application) halt(err error) error {
	if a.fatal == nil {
		a.fatal = err
		close(a.failed)
	}
	return a.fatal
}

func (a *Application) Info(context.Context, *abci.RequestInfo) (*abci.ResponseInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	info := &abci.ResponseInfo{Data: magic, AppVersion: AppVersion}
	if a.initialized {
		state, root := a.store.Tip()
		info.LastBlockHeight = state.height
		info.LastBlockAppHash = root[:]
	}
	return info, nil
}

func (a *Application) InitChain(_ context.Context, r *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	s := a.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if !matchesInit(a.doc, r) || s.tip.state.height != 0 || a.pending != nil {
		return nil, utxo.ErrGenesis
	}
	if !a.initialized {
		err := s.db.Update(func(tx *bolt.Tx) error {
			if err := s.pinned(tx); err != nil {
				return err
			}
			b, err := tx.CreateBucket(decisions)
			if err != nil {
				return err
			}
			return b.Put(heightKey(0), a.genesis[:])
		})
		if err != nil {
			return nil, a.halt(err)
		}
		s.hasDecisions = true
		a.initialized = true
	}
	return &abci.ResponseInitChain{AppHash: bytes.Clone(a.genesis[:])}, nil
}

// trial is bounded by the block input and byte limits. Its accepted
// edits belong to a single proposal and are never published to the store.
type trial struct {
	state           State
	claims          qclaims.Batch
	remaining, size int
}

func selection(s State) trial {
	var owners [4]utxo.Hash
	for i, v := range s.validators {
		owners[i] = v.Owner
	}
	s.height++
	s.changes = nil
	return trial{s, qclaims.New(s.network, s.height, owners, s.counters, s.Totals()), utxo.MaxBlockInputs, utxo.MaxBlockTxBytes}
}

func (p *trial) accept(tx *bolt.Tx, raw []byte) bool {
	return p.acceptFrom(p.state.reader(tx), raw)
}

func (p *trial) acceptFrom(read recordReader, raw []byte) bool {
	if p.remaining <= 0 || len(raw) > p.size || len(raw) > utxo.MaxTransactionBytes {
		return false
	}
	next := *p
	s := &next.state
	// A failed candidate can leave partial writes. Give it a fresh
	// overlay over the accepted edits, including any prior deletions.
	s.changes = make(map[string][]byte)
	previous := func(k []byte) ([]byte, error) { return p.state.overlay(read, k) }
	create := func(id utxo.Hash, out []Coin) error { return s.createFrom(previous, id, out) }
	if bytes.HasPrefix(raw, []byte(qclaims.Magic)) {
		o, err := next.claims.Accept(raw)
		if err != nil || create(o.ID, []Coin{{Value: o.Value, Owner: o.Owner, First: o.First}}) != nil {
			return false
		}
		next.remaining--
	} else {
		lookup := func(pt utxo.Outpoint) (Coin, error) {
			raw, err := s.overlay(previous, coinKey(pt))
			if err != nil {
				return Coin{}, err
			}
			coin, err := decodeCoin(raw)
			if err != nil {
				return Coin{}, err
			}
			s.live, err = s.live.Sub(coin.Value)
			return coin, err
		}
		spend := func(pt utxo.Outpoint) { s.changes[string(coinKey(pt))] = nil }
		if _, err := transfer(raw, s.network, s.height, &next.remaining, lookup, spend, create); err != nil {
			return false
		}
	}
	next.size -= len(raw)
	if p.state.changes != nil {
		maps.Copy(p.state.changes, s.changes)
		s.changes = p.state.changes
	}
	*p = next
	return true
}

// view serializes a proposal against a single published checkpoint.
func (a *Application) view(fn func(*bolt.Tx, State) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.committedView(fn)
}

// Every call opens its own pinned read transaction. InitChain sets
// hasDecisions under the exclusive store lock, which also guards Commit,
// resident index publication and Close. A conflicting finalization can
// still halt the application during a read, so check again before return.
func (a *Application) committedView(fn func(*bolt.Tx, State) error) error {
	s := a.store
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := a.Failure(); err != nil {
		return err
	}
	if a.Closed() {
		return bolt.ErrDatabaseNotOpen
	}
	if !s.hasDecisions {
		return utxo.ErrUninitialized
	}
	err := s.db.View(func(tx *bolt.Tx) error {
		if err := s.pinned(tx); err != nil {
			return err
		}
		return fn(tx, s.tip.state)
	})
	if fatal := a.Failure(); fatal != nil {
		return fatal
	}
	return err
}

func (a *Application) CheckTx(_ context.Context, r *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	out := &abci.ResponseCheckTx{Code: 1}
	err := a.committedView(func(tx *bolt.Tx, s State) error {
		p := selection(s)
		if r != nil && p.accept(tx, r.Tx) {
			out.Code = 0
		}
		return nil
	})
	if err != nil {
		// A halt during validation invalidates even a successful trial.
		out.Code = 1
		// FinalizeBlock before InitChain can halt with this same error.
		// Only normal pre-initialization is a routine rejection.
		if errors.Is(err, utxo.ErrUninitialized) && a.Failure() == nil {
			return out, nil
		}
	}
	return out, err
}

// RecheckGroup checks one bounded CList worker's inputs against one
// pinned read transaction. Each spend gets its own trial, even if an
// earlier entry spends the same coin. There is no callback under the
// store lock and no nested call to CheckTx.
func (a *Application) RecheckGroup(txs [][]byte) ([]*abci.ResponseCheckTx, error) {
	if len(txs) == 0 || len(txs) > 8 {
		return nil, errors.New("invalid QNR2 recheck group size")
	}
	remaining := 256 << 10
	for _, raw := range txs {
		if len(raw) > remaining {
			return nil, errors.New("QNR2 recheck group exceeds workspace")
		}
		remaining -= len(raw)
	}
	out := make([]*abci.ResponseCheckTx, len(txs))
	err := a.committedView(func(tx *bolt.Tx, s State) error {
		// A trial normally returns only an acceptance bit. Preserve an
		// authenticated read failure separately so no sibling can succeed
		// on a damaged view. Ordinary absence still returns (nil, nil).
		read := s.reader(tx)
		var failure error
		checked := func(k []byte) ([]byte, error) {
			value, err := read(k)
			if err != nil && failure == nil {
				failure = err
			}
			return value, err
		}
		for i, raw := range txs {
			p := selection(s)
			out[i] = &abci.ResponseCheckTx{Code: 1}
			if p.acceptFrom(checked, raw) {
				out[i].Code = 0
			}
			if failure != nil {
				return failure
			}
		}
		return nil
	})
	if errors.Is(err, utxo.ErrUninitialized) && a.Failure() == nil {
		for i := range out {
			out[i] = &abci.ResponseCheckTx{Code: 1}
		}
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if a.Closed() {
		return nil, bolt.ErrDatabaseNotOpen
	}
	return out, nil
}

func (a *Application) PrepareProposal(ctx context.Context, r *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
	out := &abci.ResponsePrepareProposal{}
	err := a.view(func(tx *bolt.Tx, s State) error {
		if r == nil || r.Height != s.height+1 || r.MaxTxBytes < 0 {
			return errInvalid
		}
		if a.fair {
			txs, err := fairProposal(ctx, tx, s, r.Txs, r.MaxTxBytes)
			if err != nil || txs != nil {
				out.Txs = txs
				return err
			}
		}
		p := selection(s)
		left := r.MaxTxBytes
		for _, raw := range r.Txs {
			if err := ctx.Err(); err != nil {
				return err
			}
			if p.remaining == 0 {
				break
			}
			size := types.ComputeProtoSizeForTxs([]types.Tx{raw})
			if size <= left && p.accept(tx, raw) {
				out.Txs = append(out.Txs, raw)
				left -= size
			}
		}
		return nil
	})
	return out, err
}

func (a *Application) block(r *abci.RequestFinalizeBlock) (Block, error) {
	if r == nil || r.Height < 1 || len(r.Hash) != 32 || !bytes.Equal(r.NextValidatorsHash, a.setHash) || r.DecidedLastCommit.Round < 0 || len(r.DecidedLastCommit.Votes) > 4 || (r.Height == 1 && r.DecidedLastCommit.Round != 0) {
		return Block{}, errInvalid
	}
	found := false
	for _, v := range a.doc.Validators {
		if bytes.Equal(v.Address, r.ProposerAddress) {
			found = true
			break
		}
	}
	if !found {
		return Block{}, errInvalid
	}
	b := Block{Height: r.Height, Hash: utxo.Hash(r.Hash), Time: r.Time, Transactions: r.Txs}
	for _, vote := range r.DecidedLastCommit.Votes {
		if len(vote.Validator.Address) != 20 || vote.BlockIdFlag < cmt.BlockIDFlagAbsent || vote.BlockIdFlag > cmt.BlockIDFlagNil {
			return Block{}, errInvalid
		}
		b.Votes = append(b.Votes, issuance.Vote{Address: [20]byte(vote.Validator.Address), Power: vote.Validator.Power, Flag: types.BlockIDFlag(vote.BlockIdFlag)})
	}
	return b, nil
}

func (a *Application) ProcessProposal(_ context.Context, r *abci.RequestProcessProposal) (*abci.ResponseProcessProposal, error) {
	out := &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_REJECT}
	if r == nil {
		return out, nil
	}
	b, err := a.block(&abci.RequestFinalizeBlock{Height: r.Height, Hash: r.Hash, Time: r.Time, NextValidatorsHash: r.NextValidatorsHash, ProposerAddress: r.ProposerAddress, Txs: r.Txs, DecidedLastCommit: r.ProposedLastCommit})
	if err != nil {
		return out, nil
	}
	err = a.view(func(tx *bolt.Tx, s State) error {
		if _, _, err := s.execute(tx, b); err == nil {
			out.Status = abci.ResponseProcessProposal_ACCEPT
		}
		return nil
	})
	return out, err
}
func (a *Application) InsertTx(context.Context, *abci.RequestInsertTx) (*abci.ResponseInsertTx, error) {
	return &abci.ResponseInsertTx{Code: 1}, nil
}
func (a *Application) OfferSnapshot(context.Context, *abci.RequestOfferSnapshot) (*abci.ResponseOfferSnapshot, error) {
	return &abci.ResponseOfferSnapshot{Result: abci.ResponseOfferSnapshot_REJECT}, nil
}
func (a *Application) VerifyVoteExtension(context.Context, *abci.RequestVerifyVoteExtension) (*abci.ResponseVerifyVoteExtension, error) {
	return &abci.ResponseVerifyVoteExtension{Status: abci.ResponseVerifyVoteExtension_REJECT}, nil
}
