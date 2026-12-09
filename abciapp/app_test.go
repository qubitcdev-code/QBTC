package abciapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	cryptoenc "github.com/cometbft/cometbft/crypto/encoding"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

func testGenesis(t *testing.T) ([]byte, *abci.RequestInitChain) {
	t.Helper()
	raw, err := os.ReadFile("../genesis/testdata/devnet-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := genesis.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	doc := m.CometGenesis()
	engine, err := cmtjson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	params := doc.ConsensusParams.ToProto()
	req := &abci.RequestInitChain{
		ChainId: doc.ChainID, Time: doc.GenesisTime, InitialHeight: doc.InitialHeight,
		ConsensusParams: &params, AppStateBytes: doc.AppState,
	}
	for i := len(doc.Validators) - 1; i >= 0; i-- {
		validator := doc.Validators[i]
		pub, err := cryptoenc.PubKeyToProto(validator.PubKey)
		if err != nil {
			t.Fatal(err)
		}
		req.Validators = append(req.Validators, abci.ValidatorUpdate{PubKey: pub, Power: validator.Power})
	}
	return engine, req
}

func signTransfer(t *testing.T, app *Application) []byte {
	t.Helper()
	public, private := mldsa65.NewKeyFromSeed(&[32]byte{1})
	pub := [mldsa65.PublicKeySize]byte(public.Bytes())
	configuration := app.manifest.LedgerGenesis()
	previous := configuration.Allocations[0]
	change, err := previous.Amount.Sub(utxo.AmountFromUint64(utxo.AtomicUnitsPerQBTC))
	if err != nil {
		t.Fatal(err)
	}
	tx := utxo.Transaction{
		Body: utxo.Body{
			NetworkID: configuration.NetworkID,
			Inputs:    []utxo.Outpoint{{TxID: utxo.GenesisTxID(configuration.NetworkID)}},
			Outputs: []utxo.Output{
				{Amount: change, OwnerID: previous.OwnerID, ConditionType: utxo.ConditionMLDSA65},
			},
		},
		Witnesses: []utxo.Witness{{PublicKey: pub}},
	}
	message, err := utxo.SpendMessage(tx.Body, 0, previous)
	if err != nil {
		t.Fatal(err)
	}
	if err := mldsa65.SignTo(private, message, []byte(utxo.SpendContext), false, tx.Witnesses[0].Signature[:]); err != nil {
		t.Fatal(err)
	}
	raw, err := utxo.EncodeTransaction(tx)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestABCICommitBoundaryAndReplay(t *testing.T) {
	engine, init := testGenesis(t)
	path := filepath.Join(t.TempDir(), "ledger.db")
	ctx := t.Context()

	open := func() *Application {
		t.Helper()
		app, err := Open(path, engine)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { app.Close() })
		return app
	}
	app := open()
	info, err := app.Info(ctx, &abci.RequestInfo{})
	if err != nil || info.AppVersion != utxo.AppVersion || info.LastBlockHeight != 0 || len(info.LastBlockAppHash) != 0 {
		t.Fatalf("uninitialized info: %+v, %v", info, err)
	}

	bad := *init
	bad.Validators = append([]abci.ValidatorUpdate(nil), init.Validators...)
	bad.Validators[0].Power++
	if _, err := app.InitChain(ctx, &bad); err == nil {
		t.Fatal("incorrect validator power accepted")
	}
	if info, err := app.Info(ctx, &abci.RequestInfo{}); err != nil || len(info.LastBlockAppHash) != 0 {
		t.Fatalf("invalid InitChain modified state: %+v, %v", info, err)
	}
	resp, err := app.InitChain(ctx, init)
	if err != nil || len(resp.AppHash) != 32 || resp.ConsensusParams != nil || len(resp.Validators) != 0 {
		t.Fatalf("initialization: %+v, %v", resp, err)
	}

	raw := signTransfer(t, app)
	req := &abci.RequestFinalizeBlock{Height: 1, Hash: make([]byte, 32), Txs: [][]byte{raw}}
	req.Hash[0] = 1
	first, err := app.FinalizeBlock(ctx, req)
	if err != nil || len(first.TxResults) != 1 || first.TxResults[0] == nil || first.TxResults[0].Size() != 0 ||
		first.ConsensusParamUpdates != nil || len(first.ValidatorUpdates) != 0 {
		t.Fatalf("FinalizeBlock: %+v, %v", first, err)
	}
	assertHeight(t, app, 0, resp.AppHash)

	// Shutdown before Commit. Only the genesis initialization must survive.
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app = open()
	assertHeight(t, app, 0, resp.AppHash)
	secondInit, err := app.InitChain(ctx, init)
	if err != nil || !bytes.Equal(secondInit.AppHash, resp.AppHash) {
		t.Fatalf("repeat InitChain at height zero: %+v, %v", secondInit, err)
	}
	second, err := app.FinalizeBlock(ctx, req)
	if err != nil || !bytes.Equal(second.AppHash, first.AppHash) {
		t.Fatalf("re-finalize after restart: %+v, %v", second, err)
	}
	// A caller changing its request after Finalize must not change what commits.
	raw[len(raw)-1] ^= 1
	commit, err := app.Commit(ctx, &abci.RequestCommit{})
	raw[len(raw)-1] ^= 1
	if err != nil || commit.RetainHeight != 0 {
		t.Fatalf("Commit: %+v, %v", commit, err)
	}
	assertHeight(t, app, 1, first.AppHash)

	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app = open()
	replay, err := app.FinalizeBlock(ctx, req)
	if err != nil || !bytes.Equal(replay.AppHash, first.AppHash) || len(replay.TxResults) != len(first.TxResults) {
		t.Fatalf("durable replay: %+v, %v", replay, err)
	}
	if _, err := app.Commit(ctx, &abci.RequestCommit{}); err != nil {
		t.Fatal(err)
	}
	assertHeight(t, app, 1, first.AppHash)
	if _, err := app.InitChain(ctx, init); !errors.Is(err, utxo.ErrHeight) {
		t.Fatalf("InitChain after execution: %v", err)
	}

	query, err := app.Query(ctx, &abci.RequestQuery{Path: StatePath, Height: 1})
	if err != nil || query.Code != 0 || query.Height != 1 {
		t.Fatalf("durable state query: %+v, %v", query, err)
	}
	var state StateSnapshot
	if err := json.Unmarshal(query.Value, &state); err != nil || state.BurnedFees != "1000000000000000000" || len(state.UTXOs) != 1 {
		t.Fatalf("unexpected ledger after exact replay: %+v, %v", state, err)
	}

	req.Hash[1] ^= 1
	if _, err := app.FinalizeBlock(ctx, req); !errors.Is(err, utxo.ErrConflictingBlock) {
		t.Fatalf("conflicting replay: %v", err)
	}
	select {
	case <-app.Failed():
	default:
		t.Fatal("invalid decided block did not signal a fatal fault")
	}
	assertHeight(t, app, 1, first.AppHash)
}

func TestProposalBudgetAndIsolation(t *testing.T) {
	engine, init := testGenesis(t)
	app, err := Open(filepath.Join(t.TempDir(), "ledger.db"), engine)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	ctx := t.Context()
	initial, err := app.InitChain(ctx, init)
	if err != nil {
		t.Fatal(err)
	}
	raw := signTransfer(t, app)
	prepare := &abci.RequestPrepareProposal{Height: 1, MaxTxBytes: int64(len(raw)), Txs: [][]byte{raw, raw}}
	got, err := app.PrepareProposal(ctx, prepare)
	if err != nil || len(got.Txs) != 0 {
		t.Fatalf("protobuf overhead was not reserved: %+v, %v", got, err)
	}
	prepare.MaxTxBytes = types.ComputeProtoSizeForTxs([]types.Tx{raw})
	got, err = app.PrepareProposal(ctx, prepare)
	if err != nil || len(got.Txs) != 1 || !bytes.Equal(got.Txs[0], raw) {
		t.Fatalf("exact protobuf budget did not admit one transaction: %+v, %v", got, err)
	}
	for _, tc := range []struct {
		txs    [][]byte
		status abci.ResponseProcessProposal_ProposalStatus
	}{
		{[][]byte{raw}, abci.ResponseProcessProposal_ACCEPT},
		{[][]byte{raw, raw}, abci.ResponseProcessProposal_REJECT},
		{[][]byte{{1}}, abci.ResponseProcessProposal_REJECT},
	} {
		processed, err := app.ProcessProposal(ctx, &abci.RequestProcessProposal{Height: 1, Txs: tc.txs})
		if err != nil || processed.Status != tc.status {
			t.Fatalf("ProcessProposal: %+v, %v, want %s", processed, err, tc.status)
		}
	}
	assertHeight(t, app, 0, initial.AppHash)
}

func assertHeight(t *testing.T, app *Application, height int64, hash []byte) {
	t.Helper()
	info, err := app.Info(context.Background(), &abci.RequestInfo{})
	if err != nil || info.LastBlockHeight != height || !bytes.Equal(info.LastBlockAppHash, hash) {
		t.Fatalf("durable height %d: %+v, %v", height, info, err)
	}
}
