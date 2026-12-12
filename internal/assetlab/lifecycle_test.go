package assetlab

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	utxo "github.com/qubitcdev-code/QBTC"
)

func initializedLab(t *testing.T) *Application {
	t.Helper()
	m := labManifest(t)
	raw, err := cmtjson.Marshal(m.CometGenesis())
	if err != nil {
		t.Fatal(err)
	}
	a, err := OpenApplication(filepath.Join(t.TempDir(), "experiment.db"), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	if _, err := a.store.InitChain(m.NetworkID(), m.Allocations()); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestLabDecisionSequencing(t *testing.T) {
	ctx := t.Context()
	for _, phase := range []string{"no decision", "out of order", "missing hash", "storage failure"} {
		t.Run(phase, func(t *testing.T) {
			a := initializedLab(t)
			first := &abci.RequestFinalizeBlock{Height: 1, Hash: make([]byte, 32)}
			switch phase {
			case "no decision":
				if _, err := a.Commit(ctx, &abci.RequestCommit{}); err == nil {
					t.Fatal("accepted unsolicited commit")
				}
			case "out of order":
				if _, err := a.FinalizeBlock(ctx, first); err != nil {
					t.Fatal(err)
				}
				if _, err := a.Commit(ctx, &abci.RequestCommit{}); err != nil {
					t.Fatal(err)
				}
				replay, err := a.FinalizeBlock(ctx, first)
				if err != nil {
					t.Fatal(err)
				}
				second := &abci.RequestFinalizeBlock{Height: 2, Hash: make([]byte, 32)}
				if _, err := a.FinalizeBlock(ctx, second); err == nil {
					t.Fatal("accepted next height before replay commit")
				}
				info, err := a.Info(ctx, &abci.RequestInfo{})
				if err != nil || info.LastBlockHeight != 1 || !bytes.Equal(info.LastBlockAppHash, replay.AppHash) {
					t.Fatal("durable state changed")
				}
			case "missing hash":
				if _, err := a.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{Height: 1}); err == nil {
					t.Fatal("accepted missing hash")
				}
			case "storage failure":
				if _, err := a.FinalizeBlock(ctx, first); err != nil {
					t.Fatal(err)
				}
				if err := a.store.db.Close(); err != nil {
					t.Fatal(err)
				}
				if _, err := a.Commit(ctx, &abci.RequestCommit{}); !errors.Is(err, utxo.ErrCommitUncertain) {
					t.Fatalf("commit error: %v", err)
				}
			}
			select {
			case <-a.Failed():
			default:
				t.Fatal("missing failure signal")
			}
			failure := a.Failure()
			if failure == nil {
				t.Fatal("no failure recorded")
			}
			if _, err := a.Commit(ctx, &abci.RequestCommit{}); err != failure {
				t.Fatal("continued after fatal error")
			}
			if _, err := a.CheckTx(ctx, &abci.RequestCheckTx{}); err != failure {
				t.Fatal("continued admission after fatal error")
			}
		})
	}
}

func TestLabRejectsUnknownQueryAndInvalidGenesis(t *testing.T) {
	a := initializedLab(t)
	r, err := a.Query(t.Context(), &abci.RequestQuery{Path: "/state"})
	if err != nil || r.Code == 0 {
		t.Fatal("reported success for unsupported query")
	}
	doc := a.manifest.CometGenesis()
	doc.ChainID += "x"
	path := filepath.Join(t.TempDir(), "lab.db")
	if app, err := OpenApplication(path, labEngineJSON(t, doc)); err == nil {
		app.Close()
		t.Fatal("accepted inconsistent genesis")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("touched ledger before genesis validation: %v", err)
	}
}
