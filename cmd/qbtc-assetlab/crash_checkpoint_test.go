//go:build devnet_integration

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

func checkAssetCheckpoint(t *testing.T, home string, m *assetlab.Manifest, e crashEvent, before, after *assetlab.State) {
	t.Helper()
	h := e.Height
	if h < 2 || before.Height != uint64(h-1) || after.Height != uint64(h) || len(e.Wire) == 0 {
		t.Fatalf("invalid replay bounds or missing transaction at height %d", h)
	}
	priorHash, nextHash := before.AppHash(), after.AppHash()
	if !bytes.Equal(e.AppHash, nextHash[:]) || !bytes.Equal(e.ResultsHash, state.TxResultsHash([]*abci.ExecTxResult{{}})) {
		t.Fatalf("%s marker disagrees with execution at %d", e.Point, h)
	}

	// Opening a database can recover its journal. Inspect copies of just the
	// three databases, leaving the stopped node's files for its own restart.
	config := cfg.DefaultConfig().SetRoot(t.TempDir())
	if err := os.Mkdir(config.DBDir(), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"blockstore.db", "state.db"} {
		if err := os.CopyFS(filepath.Join(config.DBDir(), name), os.DirFS(filepath.Join(home, "data", name))); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(home, "data", "qal1.db"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.DBDir(), "qal1.db")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	blockDB, err := cfg.DefaultDBProvider(&cfg.DBContext{ID: "blockstore", Config: config})
	if err != nil {
		t.Fatal(err)
	}
	defer blockDB.Close()
	blocks := store.NewBlockStore(blockDB)
	block, parent := blocks.LoadBlock(h), blocks.LoadBlock(h-1)
	meta, seen := blocks.LoadBlockMeta(h), blocks.LoadSeenCommit(h)
	if blocks.Height() != h || block == nil || parent == nil || meta == nil || seen == nil ||
		!meta.BlockID.Equals(seen.BlockID) || !bytes.Equal(meta.BlockID.Hash, e.BlockHash) ||
		len(block.Txs) != 1 || !bytes.Equal(block.Txs[0], e.Wire) {
		t.Fatalf("%s: expected the exact decided block and transaction at %d, block store height %d", e.Point, h, blocks.Height())
	}
	var validators []*types.Validator
	for _, v := range m.CometGenesis().Validators {
		validators = append(validators, types.NewValidator(v.PubKey, v.Power))
	}
	verifier := finality.Verifier{ChainID: m.ChainID(), AppVersion: assetlab.Schema, Validators: types.NewValidatorSet(validators)}
	if err := verifier.VerifyBlock(h, &types.SignedHeader{Header: &block.Header, Commit: seen}, block); err != nil {
		t.Fatalf("decided block: %v", err)
	}
	if err := verifier.VerifyBlock(h-1, &types.SignedHeader{Header: &parent.Header, Commit: block.LastCommit}, parent); err != nil {
		t.Fatalf("preceding block: %v", err)
	}

	stateDB, err := cfg.DefaultDBProvider(&cfg.DBContext{ID: "state", Config: config})
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	engine := state.NewStore(stateDB, state.StoreOptions{})
	consensus, err := engine.Load()
	if err != nil {
		t.Fatal(err)
	}
	if consensus.ChainID != m.ChainID() || consensus.LastBlockHeight != h-1 ||
		!consensus.LastBlockID.Equals(block.LastBlockID) || !consensus.LastBlockID.Equals(block.LastCommit.BlockID) ||
		!bytes.Equal(consensus.AppHash, priorHash[:]) || !bytes.Equal(block.AppHash, priorHash[:]) ||
		!bytes.Equal(consensus.LastResultsHash, block.LastResultsHash) {
		t.Fatalf("%s: expected CometBFT state at %d linked to the decided block", e.Point, h-1)
	}
	checkResponse := func(b *types.Block, appHash, resultsHash []byte) *abci.ResponseFinalizeBlock {
		t.Helper()
		response, err := engine.LoadFinalizeBlockResponse(b.Height)
		if err != nil {
			t.Fatal(err)
		}
		digest, err := finality.ResultCommitment(len(b.Txs), response.TxResults)
		if err != nil || !bytes.Equal(digest, resultsHash) || !bytes.Equal(response.AppHash, appHash) ||
			len(response.Events) != 0 || len(response.ValidatorUpdates) != 0 || response.ConsensusParamUpdates != nil {
			t.Fatalf("incorrect persisted results at height %d: %v", b.Height, err)
		}
		return response
	}
	record := checkResponse(parent, priorHash[:], block.LastResultsHash)
	durable, want := parent, before
	switch e.Point {
	case "finalize":
		if response, err := engine.LoadFinalizeBlockResponse(h); response != nil || !errors.Is(err, state.ErrNoABCIResponsesForHeight{Height: h}) {
			t.Fatalf("expected no saved response at %d before Commit, got %v, error %v", h, response, err)
		}
	case "commit", "engine":
		record = checkResponse(block, nextHash[:], e.ResultsHash)
		durable, want = block, after
	default:
		t.Fatalf("unknown crash boundary %q", e.Point)
	}
	// The handshake reads the last response separately from the height index.
	last, err := engine.LoadLastFinalizeBlockResponse(durable.Height)
	if err != nil || !proto.Equal(last, record) {
		t.Fatalf("%s: inconsistent handshake response at %d: %v", e.Point, durable.Height, err)
	}

	ledger, err := assetlab.Open(path, m.NetworkID(), m.Allocations())
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	info, err := ledger.Info()
	if err != nil {
		t.Fatal(err)
	}
	batch := []byte("QBTC/LAB/batch/1\x00")
	for _, tx := range durable.Txs {
		batch = binary.LittleEndian.AppendUint32(batch, uint32(len(tx)))
		batch = append(batch, tx...)
	}
	if !info.Initialized || info.Height != want.Height || info.AppHash != want.AppHash() ||
		!bytes.Equal(info.LastBlockHash[:], durable.Hash()) || info.BatchHash != sha256.Sum256(batch) ||
		info.TransactionCount != uint32(len(durable.Txs)) {
		t.Fatalf("%s: QAL1 replay metadata differs from block %d", e.Point, durable.Height)
	}
	snapshot, err := ledger.Snapshot()
	if err != nil || !reflect.DeepEqual(snapshot, want) {
		t.Fatalf("%s: QAL1 supply, fees, registry or outputs differ at %d: %v", e.Point, durable.Height, err)
	}
	t.Logf("%s: block store %d, consensus %d, QAL1 and saved response %d, burned %s, AppHash %x, results %x",
		e.Point, blocks.Height(), consensus.LastBlockHeight, info.Height, snapshot.Burned, info.AppHash, state.TxResultsHash(record.TxResults))
}
