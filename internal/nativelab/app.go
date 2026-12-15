package nativelab

import (
	"context"
	"errors"
	"maps"
	"sync"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

// Application uses CometBFT's mempool and local block execution. Only a
// successful Commit publishes a finalized candidate to Info and CheckTx.
type Application struct {
	abci.BaseApplication
	doc     *types.GenesisDoc
	store   *Store
	mu      sync.Mutex
	fatal   error
	failed  chan struct{}
	pending int64
}

var _ abci.Application = (*Application)(nil)

func OpenApplication(path string, engineGenesis []byte) (*Application, error) {
	doc, manifest, err := ParseEngineGenesis(engineGenesis)
	if err != nil {
		return nil, err
	}
	store, err := Open(path, manifest)
	if err != nil {
		return nil, err
	}
	return &Application{doc: doc, store: store, failed: make(chan struct{})}, nil
}

func (a *Application) Close() error            { return a.store.Close() }
func (a *Application) Failed() <-chan struct{} { return a.failed }
func (a *Application) Failure() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fatal
}

// halt runs with the lifecycle lock held. Recovery requires reopening.
func (a *Application) halt(err error) error {
	if a.fatal == nil {
		a.fatal = err
		close(a.failed)
	}
	return a.fatal
}

func (a *Application) Info(context.Context, *abci.RequestInfo) (*abci.ResponseInfo, error) {
	s, err := a.store.Snapshot()
	info := &abci.ResponseInfo{Data: magic, AppVersion: AppVersion}
	if errors.Is(err, utxo.ErrUninitialized) {
		return info, nil
	}
	if err != nil {
		return nil, err
	}
	hash := s.AppHash()
	info.LastBlockHeight = s.Height()
	info.LastBlockAppHash = hash[:]
	return info, nil
}

func (a *Application) InitChain(_ context.Context, r *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if !matchesInit(a.doc, r) {
		return nil, utxo.ErrGenesis
	}
	hash, err := a.store.InitChain(a.store.genesis.network)
	if errors.Is(err, utxo.ErrCommitUncertain) {
		return nil, a.halt(err)
	}
	if err != nil {
		return nil, err
	}
	return &abci.ResponseInitChain{AppHash: hash[:]}, nil
}

// Admit only successful transfers. Never use local vote hints to mint rewards.
type selection struct {
	state     *State
	remaining int
	bytes     int
}

func candidates(s *State) selection {
	next := *s
	next.height++
	return selection{state: &next, remaining: utxo.MaxBlockInputs, bytes: utxo.MaxBlockTxBytes}
}

func (p *selection) accept(raw []byte) bool {
	if p.remaining == 0 || len(raw) > p.bytes || len(raw) > utxo.MaxTransactionBytes {
		return false
	}
	next := *p.state
	next.coins = maps.Clone(next.coins)
	next.created = maps.Clone(next.created)
	budget := p.remaining
	if _, err := next.transfer(raw, &budget); err != nil {
		return false
	}
	p.state = &next
	p.remaining = budget
	p.bytes -= len(raw)
	return true
}

func (a *Application) CheckTx(_ context.Context, r *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	if err := a.Failure(); err != nil {
		return nil, err
	}
	s, err := a.store.Snapshot()
	if errors.Is(err, utxo.ErrUninitialized) {
		return &abci.ResponseCheckTx{Code: 1}, nil
	}
	if err != nil {
		return nil, err
	}
	p := candidates(s)
	if r == nil || !p.accept(r.Tx) {
		return &abci.ResponseCheckTx{Code: 1}, nil
	}
	return &abci.ResponseCheckTx{}, nil
}

func (a *Application) PrepareProposal(ctx context.Context, r *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
	if err := a.Failure(); err != nil {
		return nil, err
	}
	s, err := a.store.Snapshot()
	if err != nil {
		return nil, err
	}
	if r == nil || r.Height != s.Height()+1 || r.MaxTxBytes < 0 {
		return nil, errInvalid
	}
	p := candidates(s)
	left := r.MaxTxBytes
	result := &abci.ResponsePrepareProposal{}
	for _, raw := range r.Txs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		size := types.ComputeProtoSizeForTxs([]types.Tx{raw})
		if size <= left && p.accept(raw) {
			result.Txs = append(result.Txs, raw)
			left -= size
		}
	}
	return result, nil
}

func (a *Application) ProcessProposal(_ context.Context, r *abci.RequestProcessProposal) (*abci.ResponseProcessProposal, error) {
	if err := a.Failure(); err != nil {
		return nil, err
	}
	s, err := a.store.Snapshot()
	if err != nil {
		return nil, err
	}
	reject := &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_REJECT}
	if r == nil {
		return reject, nil
	}
	// Validate the candidate using the proposed embedded commit. Discard all
	// trial effects. Finalization rechecks the actual decision independently.
	_, err = a.store.execute(checkpoint{state: s}, &abci.RequestFinalizeBlock{
		Txs: r.Txs, DecidedLastCommit: r.ProposedLastCommit, Misbehavior: r.Misbehavior,
		Hash: r.Hash, Height: r.Height, Time: r.Time, NextValidatorsHash: r.NextValidatorsHash, ProposerAddress: r.ProposerAddress,
	})
	if err != nil {
		return reject, nil
	}
	return &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_ACCEPT}, nil
}

func (a *Application) FinalizeBlock(_ context.Context, r *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if r == nil || a.pending != 0 && r.Height != a.pending {
		return nil, a.halt(errInvalid)
	}
	resp, err := a.store.Finalize(r)
	if err != nil {
		return nil, a.halt(err)
	}
	a.pending = r.Height
	return resp, nil
}

func (a *Application) Commit(context.Context, *abci.RequestCommit) (*abci.ResponseCommit, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if err := a.store.Commit(); err != nil {
		return nil, a.halt(err)
	}
	a.pending = 0
	return &abci.ResponseCommit{}, nil
}

func (a *Application) InsertTx(context.Context, *abci.RequestInsertTx) (*abci.ResponseInsertTx, error) {
	return &abci.ResponseInsertTx{Code: 1}, nil
}
func (a *Application) Query(context.Context, *abci.RequestQuery) (*abci.ResponseQuery, error) {
	return &abci.ResponseQuery{Code: 1, Log: "unsupported QNR1 query"}, nil
}
func (a *Application) OfferSnapshot(context.Context, *abci.RequestOfferSnapshot) (*abci.ResponseOfferSnapshot, error) {
	return &abci.ResponseOfferSnapshot{Result: abci.ResponseOfferSnapshot_REJECT}, nil
}
func (a *Application) VerifyVoteExtension(context.Context, *abci.RequestVerifyVoteExtension) (*abci.ResponseVerifyVoteExtension, error) {
	return &abci.ResponseVerifyVoteExtension{Status: abci.ResponseVerifyVoteExtension_REJECT}, nil
}
