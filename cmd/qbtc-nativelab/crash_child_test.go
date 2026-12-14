//go:build devnet_integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	cmtstate "github.com/cometbft/cometbft/proto/tendermint/state"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/qubitcdev-code/QBTC/internal/nativelab"
)

type crashEvent struct {
	PID                                   int
	Point                                 string
	Height                                int64
	BlockHash, AppHash, ResultsHash, Wire []byte
}

func TestNativeCrashChild(t *testing.T) {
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
	target := map[string]int{"grant": 1, "reward0": 2}[op]
	if target == 0 {
		t.Fatal("expected grant or reward0")
	}
	wrap := func(app *nativelab.Application) (abci.Application, cfg.DBProvider) {
		info, err := app.Info(t.Context(), &abci.RequestInfo{})
		if err != nil || info.LastBlockHeight != 0 {
			t.Fatalf("crash child must start from genesis: %v", err)
		}
		for _, name := range []string{"crash.json", "crash.json.tmp"} {
			if _, err := os.Lstat(filepath.Join(home, name)); !os.IsNotExist(err) {
				t.Fatalf("expected fresh marker path %s", name)
			}
		}
		hook := &nativeCrashHook{Application: app, home: home, point: point, target: target}
		return hook, hook.openDB
	}
	if err := (labNetwork{}).runNode(t.Context(), home, wrap); err != nil {
		t.Fatal(err)
	}
	t.Fatal("validator stopped before the requested crash boundary")
}

type nativeCrashHook struct {
	abci.Application
	home, point  string
	target       int
	nonempty     int
	lastNonempty int64

	// The local ABCI client serializes FinalizeBlock and Commit. Only the
	// durable candidate is visible to the CometBFT database callback.
	pending   *crashEvent
	committed atomic.Pointer[crashEvent]
}

func (h *nativeCrashHook) FinalizeBlock(ctx context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	h.pending = nil
	res, err := h.Application.FinalizeBlock(ctx, req)
	if err != nil {
		return res, err
	}
	// Each payment in this fixture is the only transaction in its block.
	// Count a height only after the real Commit succeeds. Finalize retries,
	// historical replies and empty consensus rounds cannot advance the count.
	if len(req.Txs) == 0 || req.Height <= h.lastNonempty {
		return res, nil
	}
	if len(req.Txs) != 1 {
		return nil, fmt.Errorf("expected one payment at height %d", req.Height)
	}
	results, err := finality.ResultCommitment(len(req.Txs), res.TxResults)
	if err != nil {
		return nil, err
	}
	h.pending = &crashEvent{PID: os.Getpid(), Point: h.point, Height: req.Height,
		BlockHash: bytes.Clone(req.Hash), AppHash: bytes.Clone(res.AppHash), ResultsHash: results, Wire: bytes.Clone(req.Txs[0])}
	if h.nonempty+1 == h.target && h.point == "finalize" {
		h.halt(h.pending)
	}
	return res, nil
}

func (h *nativeCrashHook) Commit(ctx context.Context, req *abci.RequestCommit) (*abci.ResponseCommit, error) {
	event := h.pending
	h.pending = nil
	res, err := h.Application.Commit(ctx, req)
	if err != nil {
		return res, err
	}
	if event != nil {
		h.lastNonempty = event.Height
		h.nonempty++
		if h.nonempty != h.target {
			event = nil
		} else if h.point == "commit" {
			h.halt(event)
		}
	}
	h.committed.Store(event)
	return res, nil
}

func (h *nativeCrashHook) halt(event *crashEvent) {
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

func (h *nativeCrashHook) openDB(ctx *cfg.DBContext) (dbm.DB, error) {
	db, err := cometnode.OpenDB(ctx)
	if err != nil || ctx.ID != "state" || h.point != "engine" {
		return db, err
	}
	return &nativeCrashDB{DB: db, hook: h}, nil
}

type nativeCrashDB struct {
	dbm.DB
	hook *nativeCrashHook
}

func (d *nativeCrashDB) NewBatch() dbm.Batch {
	return &nativeCrashBatch{Batch: d.DB.NewBatch(), hook: d.hook}
}

type nativeCrashBatch struct {
	dbm.Batch
	hook  *nativeCrashHook
	event *crashEvent
}

func (b *nativeCrashBatch) Set(key, value []byte) error {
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

func (b *nativeCrashBatch) WriteSync() error {
	if b.event != nil && b.hook.committed.Load() == b.event {
		b.hook.halt(b.event)
	}
	return b.Batch.WriteSync()
}

func TestNativeCrashTargetCountsCommittedPayments(t *testing.T) {
	hook := &nativeCrashHook{Application: abci.BaseApplication{}, point: "engine", target: 2}
	commit := func() {
		t.Helper()
		if _, err := hook.Commit(t.Context(), &abci.RequestCommit{}); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(height int64, txs ...[]byte) {
		t.Helper()
		req := &abci.RequestFinalizeBlock{Height: height, Txs: txs}
		for range 2 {
			if _, err := hook.FinalizeBlock(t.Context(), req); err != nil {
				t.Fatal(err)
			}
		}
		commit()
	}
	apply(1)
	apply(2, []byte("grant"))
	commit()
	apply(3)
	apply(2, []byte("grant"))
	if hook.nonempty != 1 || hook.committed.Load() != nil {
		t.Fatal("retry or empty height counted as a payment")
	}
	wire := []byte("reward0")
	apply(4, wire)
	wire[0] = 'x'
	event := hook.committed.Load()
	if event == nil || event.Height != 4 || string(event.Wire) != "reward0" {
		t.Fatal("wrong engine boundary", event)
	}
}
