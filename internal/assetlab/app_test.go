package assetlab

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cryptoenc "github.com/cometbft/cometbft/crypto/encoding"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/devnet"
)

type assetABCIInputs struct {
	engine                       []byte
	init                         *abci.RequestInitChain
	issue, move, alternate, back []byte
	genesis, committed           utxo.Hash
}

func assetABCIExamples(t *testing.T) assetABCIInputs {
	t.Helper()
	raw, err := os.ReadFile("../../genesis/testdata/devnet-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var base map[string]json.RawMessage
	if err := json.Unmarshal(raw, &base); err != nil {
		t.Fatal(err)
	}
	a, ka := labIdentity(1)
	b, kb := labIdentity(2)
	base["allocations"] = json.RawMessage(fmt.Sprintf(`[
		{"owner_id":"%x","condition_type":1,"amount":"100"},
		{"owner_id":"%x","condition_type":1,"amount":"100"}]`, a, b))
	wrapper, err := json.Marshal(map[string]any{"experiment": "QAL1", "base": base})
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifest(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	doc := m.CometGenesis()
	engine, err := cmtjson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	params := doc.ConsensusParams.ToProto()
	init := &abci.RequestInitChain{
		ChainId: m.ChainID(), InitialHeight: 1, Time: doc.GenesisTime,
		AppStateBytes: m.CanonicalJSON(), ConsensusParams: &params,
	}
	for _, validator := range doc.Validators {
		key, err := cryptoenc.PubKeyToProto(validator.PubKey)
		if err != nil {
			t.Fatal(err)
		}
		init.Validators = append(init.Validators, abci.ValidatorUpdate{PubKey: key, Power: validator.Power})
	}
	// The engine can supply the same validator set in a different order.
	slices.Reverse(init.Validators)
	network := m.NetworkID()
	origin := hash("genesis", network[:])
	n := utxo.AmountFromUint64
	issue, issued := signedOperation(t, Body{Network: network, Op: Issue, Recipient: a,
		Quantity: n(1000), Fee: n(10), Change: n(90), Native: utxo.Outpoint{TxID: origin}}, ka)
	move, moved := signedOperation(t, Body{Network: network, Op: Transfer, Asset: issued.IssuedID, Recipient: b,
		Quantity: n(250), Fee: n(2), Change: n(88), Native: utxo.Outpoint{TxID: issued.ID},
		Tokens: []utxo.Outpoint{{TxID: issued.ID, Index: 1}}}, ka)
	// This smaller candidate competes for the transfer's native input.
	alternate, _ := signedOperation(t, Body{Network: network, Op: Issue, Recipient: a,
		Quantity: n(2), Fee: n(2), Change: n(88), Native: utxo.Outpoint{TxID: issued.ID}}, ka)
	back, _ := signedOperation(t, Body{Network: network, Op: Transfer, Asset: issued.IssuedID, Recipient: a,
		Quantity: n(1), Fee: n(1), Change: n(99), Native: utxo.Outpoint{TxID: origin, Index: 1},
		Tokens: []utxo.Outpoint{{TxID: moved.ID, Index: 1}}}, kb)
	state, err := New(network, m.Allocations())
	if err != nil {
		t.Fatal(err)
	}
	genesis := state.AppHash()
	if err := state.ApplyBlock(1, [][]byte{issue, move}); err != nil {
		t.Fatal(err)
	}
	return assetABCIInputs{engine: engine, init: init, issue: issue, move: move, alternate: alternate, back: back,
		genesis: genesis, committed: state.AppHash()}
}

func requireAssetInfo(t *testing.T, app *Application, height int64, hash []byte) {
	t.Helper()
	info, err := app.Info(t.Context(), &abci.RequestInfo{})
	if err != nil || info.AppVersion != 14401 || info.LastBlockHeight != height || !bytes.Equal(info.LastBlockAppHash, hash) {
		t.Fatalf("expected durable height %d and hash %x, got %+v, error %v", height, hash, info, err)
	}
}

func TestAssetApplicationLifecycle(t *testing.T) {
	f := assetABCIExamples(t)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "app.db")
	app, err := OpenApplication(path, f.engine)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	}()
	requireAssetInfo(t, app, 0, nil)
	if got, err := app.CheckTx(ctx, &abci.RequestCheckTx{Tx: f.issue}); err != nil || got.Code == 0 {
		t.Fatalf("expected rejection before initialization: %+v, error %v", got, err)
	}
	for name, mutate := range map[string]func(*abci.RequestInitChain){
		"other allocation": func(q *abci.RequestInitChain) {
			q.AppStateBytes = bytes.Replace(q.AppStateBytes, []byte(`"amount":"100"`), []byte(`"amount":"99"`), 1)
		},
		"chain":      func(q *abci.RequestInitChain) { q.ChainId += "-other" },
		"time":       func(q *abci.RequestInitChain) { q.Time = q.Time.Add(time.Second) },
		"height":     func(q *abci.RequestInitChain) { q.InitialHeight++ },
		"app state":  func(q *abci.RequestInitChain) { q.AppStateBytes = []byte("{}") },
		"parameters": func(q *abci.RequestInitChain) { q.ConsensusParams = nil },
		"power":      func(q *abci.RequestInitChain) { q.Validators[0].Power++ },
		"duplicate":  func(q *abci.RequestInitChain) { q.Validators[0] = q.Validators[1] },
	} {
		bad := *f.init
		bad.Validators = slices.Clone(f.init.Validators)
		mutate(&bad)
		if _, err := app.InitChain(ctx, &bad); err == nil {
			t.Fatalf("accepted mismatched %s", name)
		}
		requireAssetInfo(t, app, 0, nil)
	}
	for range 2 {
		result, err := app.InitChain(ctx, f.init)
		if err != nil || !bytes.Equal(result.AppHash, f.genesis[:]) || result.ConsensusParams != nil || len(result.Validators) != 0 {
			t.Fatalf("unexpected initialization: %+v, error %v", result, err)
		}
		requireAssetInfo(t, app, 0, f.genesis[:])
	}
	admit := func(tx []byte, accepted bool) {
		t.Helper()
		got, err := app.CheckTx(ctx, &abci.RequestCheckTx{Tx: tx})
		if err != nil || (got.Code == 0) != accepted {
			t.Fatalf("expected admission %t, got %+v, error %v", accepted, got, err)
		}
	}
	bad := bytes.Clone(f.issue)
	bad[len(bad)-1] ^= 1
	admit(bad, false)
	admit(f.issue, true)
	admit(f.move, false)
	ordered := [][]byte{f.issue, f.move}
	propose := func(maxBytes int64, txs, want [][]byte) {
		t.Helper()
		got, err := app.PrepareProposal(ctx, &abci.RequestPrepareProposal{Height: 1, MaxTxBytes: maxBytes, Txs: txs})
		if err != nil || !slices.EqualFunc(got.Txs, want, bytes.Equal) {
			t.Fatalf("unexpected selection for protobuf budget %d, error %v", maxBytes, err)
		}
	}
	exact := types.ComputeProtoSizeForTxs([]types.Tx{f.issue, f.move})
	propose(exact, [][]byte{f.move, bad, f.issue, f.issue, f.move}, ordered)
	propose(0, ordered, nil)
	if _, err := app.PrepareProposal(ctx, &abci.RequestPrepareProposal{Height: 1, MaxTxBytes: -1}); err == nil {
		t.Fatal("accepted negative transaction budget")
	}
	propose(exact-1, ordered, ordered[:1])
	propose(int64(len(f.issue)), ordered, nil)
	propose(types.ComputeProtoSizeForTxs([]types.Tx{f.issue, f.alternate}),
		[][]byte{f.issue, f.move, f.alternate}, [][]byte{f.issue, f.alternate})
	for _, tc := range []struct {
		txs  [][]byte
		want abci.ResponseProcessProposal_ProposalStatus
	}{
		{nil, abci.ResponseProcessProposal_ACCEPT},
		{ordered, abci.ResponseProcessProposal_ACCEPT},
		{[][]byte{f.move, f.issue}, abci.ResponseProcessProposal_REJECT},
		{[][]byte{f.issue, f.move, f.alternate}, abci.ResponseProcessProposal_REJECT},
		{[][]byte{bad}, abci.ResponseProcessProposal_REJECT},
	} {
		got, err := app.ProcessProposal(ctx, &abci.RequestProcessProposal{Height: 1, Txs: tc.txs})
		if err != nil || got.Status != tc.want {
			t.Fatalf("expected proposal status %s, got %+v, error %v", tc.want, got, err)
		}
	}

	req := &abci.RequestFinalizeBlock{Height: 1, Hash: bytes.Repeat([]byte{1}, 32), Txs: ordered}
	finalize := func() {
		t.Helper()
		result, err := app.FinalizeBlock(ctx, req)
		if err != nil || !bytes.Equal(result.AppHash, f.committed[:]) || len(result.ValidatorUpdates) != 0 || result.ConsensusParamUpdates != nil {
			t.Fatalf("unexpected finalized block: %+v, error %v", result, err)
		}
		digest, err := devnet.ResultCommitment(2, result.TxResults)
		// Two empty protobuf success messages form two empty Merkle leaves.
		if err != nil || hex.EncodeToString(digest) != "fe43d66afa4a9a5c4f9c9da89f4ffb52635c8f342e7ffb731d68e36c5982072a" {
			t.Fatalf("unexpected successful result commitment %x, error %v", digest, err)
		}
	}
	commit := func() {
		t.Helper()
		result, err := app.Commit(ctx, &abci.RequestCommit{})
		if err != nil || result.RetainHeight != 0 {
			t.Fatalf("unexpected commit: %+v, error %v", result, err)
		}
		requireAssetInfo(t, app, 1, f.committed[:])
	}
	finalize()
	finalize()
	requireAssetInfo(t, app, 0, f.genesis[:])
	admit(f.issue, true)
	admit(f.back, false)
	commit()
	admit(f.issue, false)
	admit(f.back, true)
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenApplication(path, f.engine)
	if err != nil {
		t.Fatal(err)
	}
	app = reopened
	requireAssetInfo(t, app, 1, f.committed[:])
	finalize()
	commit()
	if _, err := app.InitChain(ctx, f.init); err == nil {
		t.Fatal("accepted reinitialization at height one")
	}
	requireAssetInfo(t, app, 1, f.committed[:])
}

func TestAssetApplicationFatalDecision(t *testing.T) {
	f := assetABCIExamples(t)
	for _, test := range []string{"invalid suffix", "conflicting hash", "conflicting transactions"} {
		t.Run(test, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "app.db")
			app, err := OpenApplication(path, f.engine)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := app.InitChain(ctx, f.init); err != nil {
				t.Fatal(err)
			}
			req := &abci.RequestFinalizeBlock{Height: 1, Hash: bytes.Repeat([]byte{1}, 32), Txs: [][]byte{f.issue}}
			if test != "invalid suffix" {
				if _, err := app.FinalizeBlock(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			switch test {
			case "invalid suffix":
				req.Txs = [][]byte{f.issue, f.issue}
			case "conflicting hash":
				req.Hash = bytes.Repeat([]byte{2}, 32)
			case "conflicting transactions":
				req.Txs = [][]byte{f.issue, f.move}
			}
			if _, err := app.FinalizeBlock(ctx, req); err == nil || app.Failure() == nil {
				t.Fatal("invalid decided block did not halt the application")
			}
			select {
			case <-app.Failed():
			default:
				t.Fatal("failure channel was not closed")
			}
			if _, err := app.Commit(ctx, &abci.RequestCommit{}); err == nil {
				t.Fatal("committed after a fatal decision")
			}
			if err := app.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := OpenApplication(path, f.engine)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			requireAssetInfo(t, reopened, 0, f.genesis[:])
		})
	}
}

func TestAssetApplicationInputBudget(t *testing.T) {
	f := assetABCIExamples(t)
	a, err := OpenApplication(filepath.Join(t.TempDir(), "lab.db"), f.engine)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := t.Context()
	if _, err := a.InitChain(ctx, f.init); err != nil {
		t.Fatal(err)
	}
	owner, key := labIdentity(1)
	n := utxo.AmountFromUint64
	issued, err := Decode(f.issue)
	if err != nil {
		t.Fatal(err)
	}
	txs := [][]byte{f.issue}
	prev := issued.ID
	var last []byte
	for i := uint64(1); i <= 64; i++ {
		body := Body{Op: Transfer, Network: a.manifest.NetworkID(), Asset: issued.IssuedID, Recipient: owner, Quantity: n(1000), Fee: n(1), Change: n(90 - i), Native: utxo.Outpoint{TxID: prev}, Tokens: []utxo.Outpoint{{TxID: prev, Index: 1}}}
		raw, tx := signedOperation(t, body, key)
		txs = append(txs, raw)
		prev = tx.ID
		if i == 64 {
			last, _ = signedOperation(t, Body{Op: Issue, Network: body.Network, Recipient: owner, Quantity: n(1), Fee: body.Fee, Change: body.Change, Native: body.Native}, key)
		}
	}
	// After 127 inputs, skip the two-input transfer but keep its native input available.
	selection, err := a.PrepareProposal(ctx, &abci.RequestPrepareProposal{Height: 1, MaxTxBytes: utxo.MaxBlockTxBytes, Txs: append(txs, last)})
	if err != nil || len(selection.Txs) != 65 || !bytes.Equal(selection.Txs[64], last) {
		t.Fatalf("incorrect input budget selection: %v", err)
	}
	for _, tc := range []struct {
		txs  [][]byte
		want abci.ResponseProcessProposal_ProposalStatus
	}{{txs, abci.ResponseProcessProposal_REJECT}, {selection.Txs, abci.ResponseProcessProposal_ACCEPT}} {
		r, err := a.ProcessProposal(ctx, &abci.RequestProcessProposal{Height: 1, Txs: tc.txs})
		if err != nil || r.Status != tc.want {
			t.Fatalf("expected %v, got %v (%v)", tc.want, r, err)
		}
	}
}
