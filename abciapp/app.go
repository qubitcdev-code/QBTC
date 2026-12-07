// Package abciapp connects the QBTC ledger to CometBFT's ABCI protocol.
package abciapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	abci "github.com/cometbft/cometbft/abci/types"
	cryptoenc "github.com/cometbft/cometbft/crypto/encoding"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const rejected = 1

// Application stages decided blocks until CometBFT requests a durable commit.
type Application struct {
	abci.BaseApplication

	ledger   *utxo.Ledger
	manifest *genesis.Manifest
	engine   *types.GenesisDoc

	mu      sync.Mutex
	pending *stagedBlock
	fatal   error
	failed  chan struct{}
}

type stagedBlock struct {
	block  utxo.Block
	result utxo.BlockResult
}

var _ abci.Application = (*Application)(nil)

// Open validates the engine's genesis document and opens the matching ledger.
func Open(ledgerPath string, engineGenesis []byte) (*Application, error) {
	manifest, engine, err := genesis.ParseCometGenesis(engineGenesis)
	if err != nil {
		return nil, err
	}
	ledger, err := utxo.Open(ledgerPath, manifest.LedgerGenesis())
	if err != nil {
		return nil, err
	}
	return &Application{ledger: ledger, manifest: manifest, engine: engine, failed: make(chan struct{})}, nil
}

// Close closes the durable ledger after the engine has stopped.
func (a *Application) Close() error {
	return a.ledger.Close()
}

// Failed closes if the engine hands the application an invalid decided block
// or if a staged block cannot be durably committed.
func (a *Application) Failed() <-chan struct{} {
	return a.failed
}

// Failure returns the reason for a closed Failed channel.
func (a *Application) Failure() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fatal
}

func (a *Application) halt(err error) error {
	a.fatal = err
	close(a.failed)
	return err
}

// Info reports the last durable application state for the engine handshake.
func (a *Application) Info(context.Context, *abci.RequestInfo) (*abci.ResponseInfo, error) {
	state, err := a.ledger.Info()
	if err != nil {
		return nil, err
	}
	info := &abci.ResponseInfo{Data: "QBTC", AppVersion: utxo.AppVersion, LastBlockHeight: int64(state.Height)}
	if state.Initialized {
		info.LastBlockAppHash = state.AppHash[:]
	}
	return info, nil
}

// InitChain verifies the entire request against the validated genesis before
// initializing the ledger or returning the existing height-zero commitment.
func (a *Application) InitChain(_ context.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if req == nil || req.ChainId != a.engine.ChainID || !req.Time.Equal(a.engine.GenesisTime) ||
		req.InitialHeight != a.engine.InitialHeight || len(req.Validators) != len(a.engine.Validators) {
		return nil, fmt.Errorf("InitChain does not match the validated QBTC genesis")
	}
	params := a.engine.ConsensusParams.ToProto()
	if !proto.Equal(req.ConsensusParams, &params) {
		return nil, fmt.Errorf("InitChain consensus parameters do not match QBTC genesis")
	}
	m, err := genesis.Parse(req.AppStateBytes)
	if err != nil {
		return nil, fmt.Errorf("InitChain manifest: %w", err)
	}
	if m.NetworkID() != a.manifest.NetworkID() {
		return nil, fmt.Errorf("InitChain network identity does not match QBTC genesis")
	}
	keys := make(map[string]int64, len(a.engine.Validators))
	for _, validator := range a.engine.Validators {
		keys[string(validator.PubKey.Bytes())] = validator.Power
	}
	for _, validator := range req.Validators {
		key, err := cryptoenc.PubKeyFromProto(validator.PubKey)
		if err != nil {
			return nil, fmt.Errorf("InitChain validator key: %w", err)
		}
		power, ok := keys[string(key.Bytes())]
		if !ok || key.Type() != a.engine.Validators[0].PubKey.Type() || power != validator.Power {
			return nil, fmt.Errorf("InitChain validator set does not match QBTC genesis")
		}
		delete(keys, string(key.Bytes()))
	}

	hash, err := a.ledger.InitChain(m.LedgerGenesis())
	if errors.Is(err, utxo.ErrCommitUncertain) {
		return nil, a.halt(fmt.Errorf("persist InitChain: %w", err))
	}
	if err != nil {
		return nil, err
	}
	return &abci.ResponseInitChain{AppHash: hash[:]}, nil
}

// CheckTx admits only transactions valid against committed UTXOs.
func (a *Application) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	if err := a.ledger.CheckTransaction(req.Tx); err != nil {
		if isInvalidTransaction(err) || errors.Is(err, utxo.ErrUninitialized) {
			return &abci.ResponseCheckTx{Code: rejected, Log: err.Error()}, nil
		}
		return nil, err
	}
	return &abci.ResponseCheckTx{}, nil
}

// InsertTx declines the application-owned mempool protocol. The devnet uses CheckTx.
func (a *Application) InsertTx(context.Context, *abci.RequestInsertTx) (*abci.ResponseInsertTx, error) {
	return &abci.ResponseInsertTx{Code: rejected}, nil
}

func isInvalidTransaction(err error) bool {
	for _, reason := range []error{
		utxo.ErrEncoding, utxo.ErrNetwork, utxo.ErrInput, utxo.ErrOutpoint,
		utxo.ErrAmount, utxo.ErrAuthorization, utxo.ErrBlockLimit,
	} {
		if errors.Is(err, reason) {
			return true
		}
	}
	return false
}

// PrepareProposal keeps an ordered valid prefix that also fits the engine's
// protobuf data budget. Taking a prefix preserves parent-child dependencies.
func (a *Application) PrepareProposal(_ context.Context, req *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
	if req.MaxTxBytes < 0 {
		return nil, fmt.Errorf("negative proposal byte budget")
	}
	txs, err := a.ledger.PrepareProposal(req.Txs, uint64(req.MaxTxBytes))
	if err != nil {
		return nil, err
	}
	var used int64
	for i, tx := range txs {
		used += types.ComputeProtoSizeForTxs([]types.Tx{tx})
		if used > req.MaxTxBytes {
			txs = txs[:i]
			break
		}
	}
	return &abci.ResponsePrepareProposal{Txs: txs}, nil
}

// ProcessProposal rejects invalid proposed blocks without modifying the ledger.
func (a *Application) ProcessProposal(_ context.Context, req *abci.RequestProcessProposal) (*abci.ResponseProcessProposal, error) {
	if req.Height > 0 {
		_, err := a.ledger.ValidateProposal(uint64(req.Height), req.Txs)
		if err == nil {
			return &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_ACCEPT}, nil
		}
		if !isInvalidTransaction(err) && !errors.Is(err, utxo.ErrHeight) {
			return nil, err
		}
	}
	return &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_REJECT}, nil
}

// FinalizeBlock executes a candidate without making it visible to queries.
func (a *Application) FinalizeBlock(_ context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if req == nil || req.Height <= 0 || len(req.Hash) != len(utxo.Hash{}) {
		return nil, a.halt(fmt.Errorf("finalized block has an invalid height or hash"))
	}
	hash := utxo.Hash(req.Hash)
	if a.pending != nil {
		block := a.pending.block
		if block.Height != uint64(req.Height) || block.Hash != hash ||
			!slices.EqualFunc(block.Transactions, req.Txs, bytes.Equal) {
			return nil, a.halt(fmt.Errorf("conflicting FinalizeBlock before Commit at height %d", block.Height))
		}
		return finalized(a.pending.result), nil
	}

	block := utxo.Block{Height: uint64(req.Height), Hash: hash, Transactions: req.Txs}
	result, err := a.ledger.PreviewBlock(block)
	if err != nil {
		return nil, a.halt(fmt.Errorf("finalize decided block at height %d: %w", req.Height, err))
	}
	block.Transactions = make([][]byte, len(req.Txs))
	for i, tx := range req.Txs {
		block.Transactions[i] = bytes.Clone(tx)
	}
	a.pending = &stagedBlock{block: block, result: result}
	return finalized(result), nil
}

func finalized(result utxo.BlockResult) *abci.ResponseFinalizeBlock {
	txs := make([]*abci.ExecTxResult, result.TransactionCount)
	for i := range txs {
		txs[i] = &abci.ExecTxResult{}
	}
	return &abci.ResponseFinalizeBlock{AppHash: result.AppHash[:], TxResults: txs}
}

// Commit persists the staged block before acknowledging it. Block history is retained.
func (a *Application) Commit(context.Context, *abci.RequestCommit) (*abci.ResponseCommit, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fatal != nil {
		return nil, a.fatal
	}
	if a.pending == nil {
		return nil, a.halt(fmt.Errorf("Commit received without a finalized block"))
	}
	staged := a.pending
	committed, err := a.ledger.CommitBlock(staged.block)
	if err != nil {
		return nil, a.halt(fmt.Errorf("persist decided block at height %d: %w", staged.block.Height, err))
	}
	if committed != staged.result {
		return nil, a.halt(fmt.Errorf("execution result changed while persisting height %d", staged.block.Height))
	}
	a.pending = nil
	return &abci.ResponseCommit{RetainHeight: 0}, nil
}

// OfferSnapshot rejects state sync. The devnet catches up by replaying blocks.
func (a *Application) OfferSnapshot(context.Context, *abci.RequestOfferSnapshot) (*abci.ResponseOfferSnapshot, error) {
	return &abci.ResponseOfferSnapshot{Result: abci.ResponseOfferSnapshot_REJECT}, nil
}

// VerifyVoteExtension rejects vote extensions under the fixed devnet profile.
func (a *Application) VerifyVoteExtension(context.Context, *abci.RequestVerifyVoteExtension) (*abci.ResponseVerifyVoteExtension, error) {
	return &abci.ResponseVerifyVoteExtension{Status: abci.ResponseVerifyVoteExtension_REJECT}, nil
}
