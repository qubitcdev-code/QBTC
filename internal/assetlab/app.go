package assetlab

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"

	abci "github.com/cometbft/cometbft/abci/types"
	cryptoenc "github.com/cometbft/cometbft/crypto/encoding"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	utxo "github.com/qubitcdev-code/QBTC"
)

// Application implements the ABCI lifecycle for disposable QAL1 networks.
type Application struct {
	abci.BaseApplication
	manifest      *Manifest
	store         *Store
	mu            sync.Mutex
	pendingHeight int64
	failed        chan struct{}
	fatal         error
}

var _ abci.Application = (*Application)(nil)

// OpenApplication validates the derived engine genesis before accessing the ledger.
func OpenApplication(path string, engineGenesis []byte) (*Application, error) {
	m, err := ParseEngineGenesis(engineGenesis)
	if err != nil {
		return nil, err
	}
	store, err := Open(path, m.NetworkID(), m.Allocations())
	if err != nil {
		return nil, err
	}
	return &Application{manifest: m, store: store, failed: make(chan struct{})}, nil
}

func (a *Application) Close() error            { return a.store.Close() }
func (a *Application) Failed() <-chan struct{} { return a.failed }
func (a *Application) Failure() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fatal
}

// halt is called under mu. The node must stop after an invalid decision or
// ambiguous database write. Recovery starts with a freshly opened store.
func (a *Application) halt(err error) error {
	if a.fatal == nil {
		a.fatal = err
		close(a.failed)
	}
	return a.fatal
}

func (a *Application) Info(context.Context, *abci.RequestInfo) (*abci.ResponseInfo, error) {
	info, err := a.store.Info()
	if err != nil {
		return nil, err
	}
	result := &abci.ResponseInfo{Data: wireMagic, AppVersion: Schema, LastBlockHeight: int64(info.Height)}
	if info.Initialized {
		result.LastBlockAppHash = info.AppHash[:]
	}
	return result, nil
}

func (a *Application) InitChain(_ context.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	engine := a.manifest.CometGenesis()
	params := engine.ConsensusParams.ToProto()
	if req == nil || req.ChainId != engine.ChainID || !req.Time.Equal(engine.GenesisTime) || req.InitialHeight != engine.InitialHeight ||
		!proto.Equal(req.ConsensusParams, &params) || len(req.Validators) != len(engine.Validators) {
		return nil, errors.New("QAL1 InitChain does not match engine genesis")
	}
	m, err := ParseManifest(req.AppStateBytes)
	if err != nil || m.NetworkID() != a.manifest.NetworkID() {
		return nil, utxo.ErrGenesis
	}
	keys := make(map[string]int64, len(engine.Validators))
	for _, v := range engine.Validators {
		keys[string(v.PubKey.Bytes())] = v.Power
	}
	for _, v := range req.Validators {
		key, err := cryptoenc.PubKeyFromProto(v.PubKey)
		if err != nil || key.Type() != engine.Validators[0].PubKey.Type() {
			return nil, utxo.ErrGenesis
		}
		id := string(key.Bytes())
		if power, ok := keys[id]; !ok || power != v.Power {
			return nil, utxo.ErrGenesis
		}
		delete(keys, id)
	}
	initial, err := a.store.InitChain(m.NetworkID(), m.Allocations())
	if errors.Is(err, utxo.ErrCommitUncertain) {
		return nil, a.halt(err)
	}
	if err != nil {
		return nil, err
	}
	return &abci.ResponseInitChain{AppHash: initial[:]}, nil
}

func (a *Application) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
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
	if req == nil || s.ApplyBlock(s.Height+1, [][]byte{req.Tx}) != nil {
		return &abci.ResponseCheckTx{Code: 1}, nil
	}
	return &abci.ResponseCheckTx{}, nil
}

// PrepareProposal tests each candidate against the accepted prefix. Only a
// successful transition consumes input, raw byte and protobuf byte budgets.
func (a *Application) PrepareProposal(ctx context.Context, req *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
	if err := a.Failure(); err != nil {
		return nil, err
	}
	if req == nil || req.MaxTxBytes < 0 {
		return nil, errors.New("invalid QAL1 proposal request")
	}
	s, err := a.store.Snapshot()
	if err != nil {
		return nil, err
	}
	if req.Height <= 0 || uint64(req.Height) != s.Height+1 {
		return nil, utxo.ErrHeight
	}
	response := &abci.ResponsePrepareProposal{}
	remaining := req.MaxTxBytes
	var used budget
	for _, raw := range req.Txs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		size := types.ComputeProtoSizeForTxs([]types.Tx{raw})
		if size > remaining {
			continue
		}
		tx, err := Decode(raw)
		if err != nil {
			continue
		}
		charge := used
		if charge.charge(len(raw), 1+len(tx.Tokens)) != nil {
			continue
		}
		candidate := *s
		candidate.Assets = maps.Clone(s.Assets)
		candidate.Outputs = maps.Clone(s.Outputs)
		if candidate.apply(tx) != nil || candidate.Validate() != nil {
			continue
		}
		response.Txs = append(response.Txs, raw)
		remaining -= size
		used = charge
		s = &candidate
	}
	return response, nil
}

func (a *Application) ProcessProposal(_ context.Context, req *abci.RequestProcessProposal) (*abci.ResponseProcessProposal, error) {
	if err := a.Failure(); err != nil {
		return nil, err
	}
	s, err := a.store.Snapshot()
	if err != nil {
		return nil, err
	}
	if req == nil || req.Height <= 0 || s.ApplyBlock(uint64(req.Height), req.Txs) != nil {
		return &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_REJECT}, nil
	}
	return &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_ACCEPT}, nil
}

func (a *Application) FinalizeBlock(_ context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if req == nil || req.Height <= 0 || len(req.Hash) != len(utxo.Hash{}) {
		return nil, a.halt(errors.New("invalid QAL1 decision height or hash"))
	}
	// Exact replay of a durable block does not stage a Store candidate.
	// It still requires its own ABCI Commit before the next decision.
	if a.pendingHeight != 0 && req.Height != a.pendingHeight {
		return nil, a.halt(errors.New("another QAL1 decision is pending"))
	}
	result, err := a.store.Finalize(utxo.Block{Height: uint64(req.Height), Hash: utxo.Hash(req.Hash), Transactions: req.Txs})
	if err != nil {
		return nil, a.halt(fmt.Errorf("finalize QAL1 height %d: %w", req.Height, err))
	}
	a.pendingHeight = req.Height
	txs := make([]*abci.ExecTxResult, result.TransactionCount)
	for i := range txs {
		txs[i] = &abci.ExecTxResult{}
	}
	return &abci.ResponseFinalizeBlock{AppHash: result.AppHash[:], TxResults: txs}, nil
}

func (a *Application) Commit(context.Context, *abci.RequestCommit) (*abci.ResponseCommit, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if a.pendingHeight == 0 {
		return nil, a.halt(errors.New("QAL1 Commit without FinalizeBlock"))
	}
	if err := a.store.Commit(); err != nil {
		return nil, a.halt(err)
	}
	a.pendingHeight = 0
	return &abci.ResponseCommit{}, nil
}

// Use the engine mempool and full block replay with no vote extensions.
func (a *Application) InsertTx(context.Context, *abci.RequestInsertTx) (*abci.ResponseInsertTx, error) {
	return &abci.ResponseInsertTx{Code: 1}, nil
}
func (a *Application) OfferSnapshot(context.Context, *abci.RequestOfferSnapshot) (*abci.ResponseOfferSnapshot, error) {
	return &abci.ResponseOfferSnapshot{Result: abci.ResponseOfferSnapshot_REJECT}, nil
}
func (a *Application) VerifyVoteExtension(context.Context, *abci.RequestVerifyVoteExtension) (*abci.ResponseVerifyVoteExtension, error) {
	return &abci.ResponseVerifyVoteExtension{Status: abci.ResponseVerifyVoteExtension_REJECT}, nil
}

// No QAL1 query paths are implemented yet.
func (a *Application) Query(context.Context, *abci.RequestQuery) (*abci.ResponseQuery, error) {
	return &abci.ResponseQuery{Code: 1, Log: "unsupported QAL1 query"}, nil
}
