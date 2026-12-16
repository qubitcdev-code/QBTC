package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func TestRetentionProvisioning(t *testing.T) {
	for _, compact := range []bool{false, true} {
		root := filepath.Join(t.TempDir(), "fresh")
		args := []string{"init", "--root", root, "--experimental"}
		if compact {
			args = append(args, "--compact-validators")
		}
		if err := run(t.Context(), args); err != nil {
			t.Fatal(err)
		}
		if err := run(t.Context(), []string{"start", "--experimental", "--home", root, "--compact-validators"}); err == nil {
			t.Fatal("accepted start-time retention change")
		}
		for i := 0; i <= validators; i++ {
			home := filepath.Join(root, fmt.Sprintf("node%d", i))
			var id identity
			if err := readRecord(filepath.Join(home, "qnr2.json"), &id); err != nil {
				t.Fatal(err)
			}
			cfg := labNetwork{}.configuration(home, id)
			dir := cfg.DBDir()
			if !id.valid() || id.checkRetention(dir) != nil {
				t.Fatal("invalid generated retention settings", i)
			}
			if compact && i < validators {
				if id.Retention != compactProfile || cfg.TxIndex.Indexer != "null" {
					t.Fatal("validator not compact", i)
				}
				changed := id
				changed.Retention = ""
				if changed.checkRetention(dir) == nil {
					t.Fatal("missing profile accepted")
				}
				changed = id
				changed.Chain += "x"
				if changed.checkRetention(dir) == nil {
					t.Fatal("wrong chain accepted")
				}
				if id.checkRetention(filepath.Join(root, fmt.Sprintf("node%d", (i+1)%validators), "data")) == nil {
					t.Fatal("wrong node data accepted")
				}
				path := filepath.Join(dir, "tx_index.db")
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if id.checkRetention(dir) == nil {
					t.Fatal("existing tx index accepted")
				}
			} else {
				if id.Retention != "" || cfg.TxIndex.Indexer != "kv" {
					t.Fatal("archive settings changed", i)
				}
				id.Retention = compactProfile
				if id.checkRetention(dir) == nil || (i == validators && id.valid()) {
					t.Fatal("accepted profile change")
				}
			}
			id.Retention = "unsupported"
			if id.valid() {
				t.Fatal("unknown profile accepted")
			}
		}
	}
}

func TestRetainOnlyAfterDurableCommit(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "lab")
	_, err := initialize(root, 28656, 1, true)
	must(err)
	raw, err := os.ReadFile(filepath.Join(root, "node0", "config", "genesis.json"))
	must(err)
	doc, _, err := qledger.ParseEngineGenesis(raw)
	must(err)
	chain, err := sm.MakeGenesisState(doc)
	must(err)
	path := filepath.Join(root, "node0", "data", "qnr2.db")
	open := func() compactApp {
		app, err := qledger.OpenApplication(path, raw)
		must(err)
		return compactApp{app}
	}
	a := open()
	defer func() { a.Close() }()
	if res, err := a.Commit(ctx, nil); err == nil || res != nil {
		t.Fatal("uninitialized commit accepted")
	}
	params := doc.ConsensusParams.ToProto()
	_, err = a.InitChain(ctx, &abci.RequestInitChain{Time: doc.GenesisTime, ChainId: doc.ChainID, InitialHeight: 1, Validators: types.TM2PB.ValidatorUpdates(chain.Validators), ConsensusParams: &params, AppStateBytes: doc.AppState})
	must(err)
	commit := func(expected int64) {
		t.Helper()
		got, err := a.Commit(ctx, nil)
		must(err)
		if got.RetainHeight != expected {
			t.Fatalf("retention %d, expected %d", got.RetainHeight, expected)
		}
	}
	for h := int64(1); h <= 96; h++ {
		req := &abci.RequestFinalizeBlock{Height: h, Hash: bytes.Repeat([]byte{byte(h)}, 32), Time: doc.GenesisTime.Add(time.Duration(h-1) * time.Second), NextValidatorsHash: chain.Validators.Hash(), ProposerAddress: doc.Validators[0].Address}
		if h > 1 {
			for _, v := range doc.Validators {
				req.DecidedLastCommit.Votes = append(req.DecidedLastCommit.Votes, abci.VoteInfo{Validator: abci.Validator{Address: v.Address, Power: v.Power}, BlockIdFlag: cmt.BlockIDFlagCommit})
			}
		}
		prediction, err := a.FinalizeBlock(ctx, req)
		must(err)
		if h == 80 {
			// Lose the uncommitted preview at the first pruning boundary.
			must(a.Close())
			a = open()
			commit(0)
			if tip, _ := a.Store().Tip(); tip.Height() != 79 {
				t.Fatal("preview persisted")
			}
			retry, err := a.FinalizeBlock(ctx, req)
			must(err)
			if !bytes.Equal(prediction.AppHash, retry.AppHash) {
				t.Fatal("replayed preview mismatch")
			}
		}
		commit(map[int64]int64{80: 17, 96: 33}[h])
		if h == 80 {
			must(a.Close())
			a = open()
			retry, err := a.FinalizeBlock(ctx, req)
			must(err)
			if !bytes.Equal(prediction.AppHash, retry.AppHash) {
				t.Fatal("reopened root mismatch")
			}
			commit(0)
		}
		commit(0)
	}
	must(a.Close())
	a = open()
	must(a.Store().Audit())
	for _, h := range []int64{1, 17, 33, 80, 96} {
		_, err := a.Store().HistoricalRoot(h)
		must(err)
	}
}
