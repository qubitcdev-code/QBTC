//go:build devnet_integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	cmtstate "github.com/cometbft/cometbft/proto/tendermint/state"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

type crashEvent struct {
	PID                                   int
	Point                                 string
	Height                                int64
	BlockHash, AppHash, ResultsHash, Wire []byte
}

func TestAssetCrashChild(t *testing.T) {
	separator := slices.Index(os.Args, "--")
	if separator < 0 || separator == len(os.Args)-1 {
		t.Skip("only runs as a recovery test subprocess")
	}
	args := os.Args[separator+1:]
	if len(args) != 3 {
		t.Fatal("expected -- HOME POINT OP")
	}
	home, point, op := args[0], args[1], args[2]
	if home == "" || (point != "finalize" && point != "commit" && point != "engine") {
		t.Fatal("expected a node home and finalize, commit or engine")
	}
	operation := map[string]byte{"issue": assetlab.Issue, "transfer": assetlab.Transfer}[op]
	if operation == 0 {
		t.Fatal("expected issue or transfer")
	}
	wrap := func(app *assetlab.Application) (abci.Application, cfg.DBProvider) {
		hook := &assetCrashHook{Application: app, home: home, point: point, op: operation}
		return hook, hook.openDB
	}
	if err := (labNetwork{}).runNode(t.Context(), home, wrap); err != nil {
		t.Fatal(err)
	}
	t.Fatal("validator stopped before the requested crash boundary")
}

type assetCrashHook struct {
	abci.Application
	home, point string
	op          byte

	// The local ABCI client serializes FinalizeBlock and Commit. Only the
	// durable candidate is visible to the CometBFT database callback.
	pending   *crashEvent
	committed atomic.Pointer[crashEvent]
}

func (h *assetCrashHook) FinalizeBlock(ctx context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	h.pending = nil
	res, err := h.Application.FinalizeBlock(ctx, req)
	if err != nil {
		return res, err
	}
	for _, raw := range req.Txs {
		tx, err := assetlab.Decode(raw)
		if err != nil {
			return nil, err
		}
		if tx.Op != h.op {
			continue
		}
		results, err := finality.ResultCommitment(len(req.Txs), res.TxResults)
		if err != nil {
			return nil, err
		}
		h.pending = &crashEvent{PID: os.Getpid(), Point: h.point, Height: req.Height,
			BlockHash: bytes.Clone(req.Hash), AppHash: bytes.Clone(res.AppHash), ResultsHash: results, Wire: bytes.Clone(raw)}
		if h.point == "finalize" {
			h.halt(h.pending)
		}
		break
	}
	return res, nil
}

func (h *assetCrashHook) Commit(ctx context.Context, req *abci.RequestCommit) (*abci.ResponseCommit, error) {
	event := h.pending
	h.pending = nil
	res, err := h.Application.Commit(ctx, req)
	if err != nil {
		return res, err
	}
	if event != nil && h.point == "commit" {
		h.halt(event)
	}
	h.committed.Store(event)
	return res, nil
}

func (h *assetCrashHook) halt(event *crashEvent) {
	data, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	marker := filepath.Join(h.home, "crash.json")
	if err := writeNew(marker+".tmp", data); err != nil {
		panic(err)
	}
	if err := os.Rename(marker+".tmp", marker); err != nil {
		panic(err)
	}
	// The parent validates the complete marker and sends SIGKILL.
	select {}
}

func (h *assetCrashHook) openDB(ctx *cfg.DBContext) (dbm.DB, error) {
	db, err := cometnode.OpenDB(ctx)
	if err != nil || ctx.ID != "state" || h.point != "engine" {
		return db, err
	}
	return &assetCrashDB{DB: db, hook: h}, nil
}

type assetCrashDB struct {
	dbm.DB
	hook *assetCrashHook
}

func (d *assetCrashDB) NewBatch() dbm.Batch {
	return &assetCrashBatch{Batch: d.DB.NewBatch(), hook: d.hook}
}

type assetCrashBatch struct {
	dbm.Batch
	hook  *assetCrashHook
	event *crashEvent
}

func (b *assetCrashBatch) Set(key, value []byte) error {
	// CometBFT v0.40.1 also writes other batches in the state database.
	// Match the precise decided block and both execution commitments.
	if bytes.Equal(key, []byte("stateKey")) {
		b.event = nil
		if event := b.hook.committed.Load(); event != nil {
			var state cmtstate.State
			if err := state.Unmarshal(value); err != nil {
				return err
			}
			if state.LastBlockHeight == event.Height && bytes.Equal(state.LastBlockID.Hash, event.BlockHash) &&
				bytes.Equal(state.AppHash, event.AppHash) && bytes.Equal(state.LastResultsHash, event.ResultsHash) {
				b.event = event
			}
		}
	}
	return b.Batch.Set(key, value)
}

func (b *assetCrashBatch) WriteSync() error {
	if b.event != nil && b.hook.committed.Load() == b.event {
		b.hook.halt(b.event)
	}
	return b.Batch.WriteSync()
}
