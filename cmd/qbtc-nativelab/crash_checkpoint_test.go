//go:build devnet_integration

package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/qubitcdev-code/QBTC/internal/nativelab"
)

func checkNativeCheckpoint(t *testing.T, home string, genesis []byte, e crashEvent, before, after *nativelab.Report) {
	t.Helper()
	doc, _, err := nativelab.ParseEngineGenesis(genesis)
	requireOK(t, err)
	h := e.Height
	if h < 2 || before == nil || after == nil || before.Height != h-1 || after.Height != h ||
		before.ChainID != doc.ChainID || after.ChainID != doc.ChainID ||
		before.SuccessorHash != after.BlockHash || hex.EncodeToString(e.BlockHash) != after.BlockHash ||
		hex.EncodeToString(e.AppHash) != after.AppHash || hex.EncodeToString(e.ResultsHash) != after.ResultsHash ||
		len(e.Wire) == 0 || len(after.Transactions) != 1 || after.Transactions[0] != hex.EncodeToString(types.Tx(e.Wire).Hash()) {
		t.Fatalf("%s: crash marker disagrees with signed reports at height %d", e.Point, h)
	}

	// Recovery may modify database files. Leave the stopped node untouched
	// for its own handshake, and copy neither signing keys nor wallets.
	config := cfg.DefaultConfig().SetRoot(t.TempDir())
	dir := config.DBDir()
	requireOK(t, os.Mkdir(dir, 0700))
	for _, name := range []string{"blockstore.db", "state.db"} {
		requireOK(t, os.CopyFS(filepath.Join(dir, name), os.DirFS(filepath.Join(home, "data", name))))
	}
	raw, err := os.ReadFile(filepath.Join(home, "data", "qnr1.db"))
	requireOK(t, err)
	path := filepath.Join(dir, "qnr1.db")
	requireOK(t, os.WriteFile(path, raw, 0600))
	app, err := nativelab.OpenApplication(path, genesis)
	requireOK(t, err)
	defer app.Close()
	requireOK(t, app.CheckStartup(dir))

	blockDB, err := cfg.DefaultDBProvider(&cfg.DBContext{ID: "blockstore", Config: config})
	requireOK(t, err)
	defer blockDB.Close()
	blocks := store.NewBlockStore(blockDB)
	block, parent := blocks.LoadBlock(h), blocks.LoadBlock(h-1)
	meta, seen := blocks.LoadBlockMeta(h), blocks.LoadSeenCommit(h)
	if blocks.Height() != h || block == nil || parent == nil || meta == nil || seen == nil ||
		!meta.BlockID.Equals(seen.BlockID) || !bytes.Equal(meta.BlockID.Hash, e.BlockHash) ||
		hex.EncodeToString(parent.Hash()) != before.BlockHash ||
		len(block.Txs) != 1 || !bytes.Equal(block.Txs[0], e.Wire) {
		t.Fatalf("%s: expected the exact decision and transaction at %d, block store height %d", e.Point, h, blocks.Height())
	}
	initial, err := state.MakeGenesisState(doc)
	requireOK(t, err)
	verifier := finality.Verifier{ChainID: doc.ChainID, AppVersion: nativelab.AppVersion, Validators: initial.Validators}
	requireOK(t, verifier.VerifyBlock(h, &types.SignedHeader{Header: &block.Header, Commit: seen}, block))
	requireOK(t, verifier.VerifyBlock(h-1, &types.SignedHeader{Header: &parent.Header, Commit: block.LastCommit}, parent))

	stateDB, err := cfg.DefaultDBProvider(&cfg.DBContext{ID: "state", Config: config})
	requireOK(t, err)
	defer stateDB.Close()
	engine := state.NewStore(stateDB, state.StoreOptions{})
	consensus, err := engine.Load()
	requireOK(t, err)
	if consensus.ChainID != doc.ChainID || consensus.LastBlockHeight != h-1 ||
		!consensus.LastBlockID.Equals(block.LastBlockID) || !consensus.LastBlockID.Equals(block.LastCommit.BlockID) ||
		!consensus.LastBlockTime.Equal(parent.Time) || hex.EncodeToString(consensus.AppHash) != before.AppHash ||
		hex.EncodeToString(consensus.LastResultsHash) != before.ResultsHash || !bytes.Equal(consensus.AppHash, block.AppHash) ||
		!bytes.Equal(consensus.LastResultsHash, block.LastResultsHash) {
		t.Fatalf("%s: consensus must still commit to the signed parent at %d", e.Point, h-1)
	}
	checkResponse := func(response *abci.ResponseFinalizeBlock, want *nativelab.Report, count int) {
		t.Helper()
		if response == nil {
			t.Fatal("missing response at", want.Height)
		}
		digest, err := finality.ResultCommitment(count, response.TxResults)
		requireOK(t, err)
		if hex.EncodeToString(digest) != want.ResultsHash || hex.EncodeToString(response.AppHash) != want.AppHash ||
			len(response.Events) != 0 || len(response.ValidatorUpdates) != 0 || response.ConsensusParamUpdates != nil {
			t.Fatal("response differs from signed report at", want.Height)
		}
	}
	record, err := engine.LoadFinalizeBlockResponse(h - 1)
	requireOK(t, err)
	checkResponse(record, before, len(parent.Txs))
	durable := before
	switch e.Point {
	case "finalize":
		if got, err := engine.LoadFinalizeBlockResponse(h); got != nil || !errors.Is(err, state.ErrNoABCIResponsesForHeight{Height: h}) {
			t.Fatalf("unexpected saved response at %d before Commit: %v", h, err)
		}
	case "commit", "engine":
		durable = after
		record, err = engine.LoadFinalizeBlockResponse(h)
		requireOK(t, err)
		checkResponse(record, after, len(block.Txs))
	default:
		t.Fatalf("unknown crash boundary %q", e.Point)
	}
	last, err := engine.LoadLastFinalizeBlockResponse(durable.Height)
	requireOK(t, err)
	if !proto.Equal(last, record) {
		t.Fatal("handshake response disagrees with height index at", durable.Height)
	}

	checkInfo := func(want *nativelab.Report) {
		t.Helper()
		info, err := app.Info(t.Context(), &abci.RequestInfo{})
		requireOK(t, err)
		if info == nil || info.AppVersion != nativelab.AppVersion || info.LastBlockHeight != want.Height ||
			hex.EncodeToString(info.LastBlockAppHash) != want.AppHash {
			t.Fatalf("%s: wrong QNR1 checkpoint at %d", e.Point, want.Height)
		}
	}
	checkInfo(durable)
	// Replay the exact decision on the copy. Only the finalize boundary
	// may advance the application. A subsequent retry must be a no-op.
	req := &abci.RequestFinalizeBlock{
		Hash: block.Hash(), Height: h, Time: block.Time, Txs: block.Txs.ToSliceOfBytes(),
		DecidedLastCommit: state.BuildLastCommitInfo(block, initial.Validators, doc.InitialHeight),
		ProposerAddress:   block.ProposerAddress, NextValidatorsHash: block.NextValidatorsHash,
		Misbehavior: block.Evidence.Evidence.ToABCI(),
	}
	want := durable
	for range 2 {
		response, err := app.FinalizeBlock(t.Context(), req)
		requireOK(t, err)
		checkResponse(response, after, len(block.Txs))
		checkInfo(want)
		_, err = app.Commit(t.Context(), &abci.RequestCommit{})
		requireOK(t, err)
		checkInfo(after)
		want = after
	}
	t.Logf("%s: decision %d, consensus %d, durable QNR1 and saved response %d, replay AppHash %s, results %s, burned %s",
		e.Point, blocks.Height(), consensus.LastBlockHeight, durable.Height, after.AppHash, after.ResultsHash, after.Burned)
}

// Reopen the actual recovered home after shutdown. The signed endpoint
// history alone cannot establish that these responses reached the journal.
func checkRecoveredHome(t *testing.T, home string, genesis []byte, reports ...*nativelab.Report) {
	t.Helper()
	doc, _, err := nativelab.ParseEngineGenesis(genesis)
	requireOK(t, err)
	initial, err := state.MakeGenesisState(doc)
	requireOK(t, err)
	config := cfg.DefaultConfig().SetRoot(home)
	dir := config.DBDir()
	requireOK(t, cometnode.CheckExactStoredGenesis(dir, doc))
	app, err := nativelab.OpenApplication(filepath.Join(dir, "qnr1.db"), genesis)
	requireOK(t, err)
	defer app.Close()
	requireOK(t, app.CheckStartup(dir))
	info, err := app.Info(t.Context(), &abci.RequestInfo{})
	requireOK(t, err)
	blockDB, err := cfg.DefaultDBProvider(&cfg.DBContext{ID: "blockstore", Config: config})
	requireOK(t, err)
	defer blockDB.Close()
	blocks := store.NewBlockStore(blockDB)
	for _, report := range reports {
		b := blocks.LoadBlock(report.Height)
		if info.LastBlockHeight <= report.Height || b == nil || hex.EncodeToString(b.Hash()) != report.BlockHash {
			t.Fatalf("recovered home lacks signed history through %d", report.Height+1)
		}
		r, err := app.FinalizeBlock(t.Context(), &abci.RequestFinalizeBlock{
			Hash: b.Hash(), Height: b.Height, Time: b.Time, Txs: b.Txs.ToSliceOfBytes(),
			DecidedLastCommit: state.BuildLastCommitInfo(b, initial.Validators, doc.InitialHeight),
			ProposerAddress:   b.ProposerAddress, NextValidatorsHash: b.NextValidatorsHash,
			Misbehavior: b.Evidence.Evidence.ToABCI(),
		})
		requireOK(t, err)
		digest, err := finality.ResultCommitment(len(b.Txs), r.TxResults)
		requireOK(t, err)
		if hex.EncodeToString(r.AppHash) != report.AppHash || hex.EncodeToString(digest) != report.ResultsHash {
			t.Fatal("recovered journal disagrees at", report.Height)
		}
		_, err = app.Commit(t.Context(), &abci.RequestCommit{})
		requireOK(t, err)
		current, err := app.Info(t.Context(), &abci.RequestInfo{})
		requireOK(t, err)
		if !proto.Equal(info, current) {
			t.Fatal("historical replay changed the durable tip")
		}
		t.Logf("reopened recovered ledger at %d and verified signed execution at %d", info.LastBlockHeight, report.Height)
	}
}
