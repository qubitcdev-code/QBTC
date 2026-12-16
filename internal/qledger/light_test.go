package qledger

import (
	"bytes"
	"context"
	"math"
	"path/filepath"
	"reflect"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

type walletFixture struct {
	app                *Application
	light              *Light
	points             []utxo.Outpoint
	before, after      *abci.ResponseQuery
	current, successor *types.Block
}

func (f walletFixture) signed(t *testing.T, b *types.Block, flag types.BlockIDFlag) *types.SignedHeader {
	t.Helper()
	return &types.SignedHeader{Header: &b.Header, Commit: proofCommit(t, f.app.doc, b, flag)}
}

func (f walletFixture) query(t *testing.T, height int64) *abci.ResponseQuery {
	t.Helper()
	raw, err := EncodePoints(f.points)
	appMust(t, err)
	got, err := f.app.Query(t.Context(), &abci.RequestQuery{Path: UTXOPath, Height: height, Prove: true, Data: raw})
	appMust(t, err)
	if got.Code != 0 {
		t.Fatal(got.Log)
	}
	return got
}

// Three dependent transfers produce an unbalanced transaction tree.
// The first intermediate output is absent before and after the block.
func makeWallet(t *testing.T) walletFixture {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "wallet.db")
	a := testApplication(t, path)
	light, err := NewLight(ledgerManifest(t))
	appMust(t, err)
	_, init := appProfile(t)
	genesis, err := a.InitChain(ctx, init)
	appMust(t, err)
	state, err := sm.MakeGenesisState(a.doc)
	appMust(t, err)
	state.Version.Consensus.App = AppVersion
	state.AppHash = genesis.AppHash
	state.LastResultsHash = sm.TxResultsHash(nil)
	s, _ := a.Store().Tip()
	grant := utxo.Outpoint{TxID: digest("grant", s.network[:], make([]byte, 4))}
	coin, err := a.Store().Lookup(grant)
	appMust(t, err)
	tx1, mid := signLedger(t, s, grant, coin, 8)
	tx2, mid2 := signLedger(t, s, mid, Coin{Value: utxo.AmountFromUint64(92), Owner: coin.Owner, First: 2}, 4)
	tx3, to := signLedger(t, s, mid2, Coin{Value: utxo.AmountFromUint64(88), Owner: coin.Owner, First: 2}, 4)
	f := walletFixture{app: a, light: light, points: []utxo.Outpoint{grant, mid, to}}
	prev := &types.Commit{}
	var parent *types.Block
	for h := int64(1); h <= 3; h++ {
		var txs []types.Tx
		if h == 2 {
			txs = []types.Tx{tx1, tx2, tx3}
		}
		b, err := state.MakeBlock(h, txs, prev, nil, a.doc.Validators[0].Address)
		appMust(t, err)
		if h == 3 {
			f.successor = b
			break
		}
		c := proofCommit(t, a.doc, b, types.BlockIDFlagCommit)
		appMust(t, light.VerifyHeader(h, &types.SignedHeader{Header: &b.Header, Commit: c}))
		in, err := VerifyBlock(a.doc, parent, b, c)
		appMust(t, err)
		final, err := a.FinalizeBlock(ctx, appRequest(a, in))
		appMust(t, err)
		if h == 2 {
			f.current = b
			f.before = f.query(t, 0)
		}
		_, err = a.Commit(ctx, nil)
		appMust(t, err)
		state.LastBlockID, state.LastBlockHeight, state.LastBlockTime = c.BlockID, h, b.Time
		state.LastValidators = state.Validators
		state.AppHash = final.AppHash
		state.LastResultsHash = sm.TxResultsHash(final.TxResults)
		prev, parent = c, b
	}
	f.after = f.query(t, 2)
	appMust(t, a.Close())
	f.app = testApplication(t, path)
	return f
}

func TestWalletSnapshot(t *testing.T) {
	f := makeWallet(t)
	current := f.signed(t, f.current, types.BlockIDFlagNil)
	next := f.signed(t, f.successor, types.BlockIDFlagAbsent)
	old, err := f.light.VerifyCoins(f.points, f.before, current)
	appMust(t, err)
	if f.before.Height != 1 || old[0] == nil || old[0].Value != utxo.AmountFromUint64(100) || old[1] != nil || old[2] != nil {
		t.Fatal("unpublished preview visible")
	}
	if !reflect.DeepEqual(f.after, f.query(t, 0)) {
		t.Fatal("proof changed on reopen")
	}
	// Use the same JSON encoding as the CometBFT RPC.
	raw, err := cmtjson.Marshal(ctypes.ResultABCIQuery{Response: *f.after})
	appMust(t, err)
	var restored ctypes.ResultABCIQuery
	appMust(t, cmtjson.Unmarshal(raw, &restored))
	now, err := f.light.VerifyCoins(f.points, &restored.Response, next)
	appMust(t, err)
	want := Coin{Value: utxo.AmountFromUint64(84), Owner: old[0].Owner, First: 2}
	if f.after.Height != 2 || now[0] != nil || now[1] != nil || now[2] == nil || *now[2] != want {
		t.Fatal("wrong current snapshot")
	}

	for _, bad := range []*types.SignedHeader{nil, {}, current} {
		if _, err = f.light.VerifyCoins(f.points, f.after, bad); err == nil {
			t.Fatal("accepted missing or wrong successor")
		}
	}
	for _, mutate := range []func(*abci.ResponseQuery){
		func(r *abci.ResponseQuery) { r.Code = 1 },
		func(r *abci.ResponseQuery) { r.Height = 1 },
		func(r *abci.ResponseQuery) { r.Height = math.MaxInt64 },
		func(r *abci.ResponseQuery) { r.Key[0] ^= 1 },
		func(r *abci.ResponseQuery) { r.Value[2] = 0 },
		func(r *abci.ResponseQuery) { r.Value[0] = 2 },
		func(r *abci.ResponseQuery) { r.Value[3] ^= 1 },
		func(r *abci.ResponseQuery) { r.Value = append(r.Value, 0) },
		func(r *abci.ResponseQuery) { r.Value = r.Value[:4] },
		func(r *abci.ResponseQuery) { r.Value = []byte{0, 0, 0} },
		func(r *abci.ResponseQuery) { r.ProofOps.Ops[1].Type = "other" },
		func(r *abci.ResponseQuery) { r.ProofOps.Ops[0].Key[1] ^= 1 },
		func(r *abci.ResponseQuery) { r.ProofOps.Ops[0].Data[3] ^= 1 },
		func(r *abci.ResponseQuery) { r.ProofOps.Ops = r.ProofOps.Ops[:1] },
		func(r *abci.ResponseQuery) { r.ProofOps = nil },
	} {
		r := f.query(t, 0)
		mutate(r)
		if got, err := f.light.VerifyCoins(f.points, r, next); err == nil || got != nil {
			t.Fatal("accepted malformed proof")
		}
	}
}

func TestWalletQueryLimits(t *testing.T) {
	f := makeWallet(t)
	points := make([]utxo.Outpoint, MaxQueryPoints)
	for i := range points {
		points[i].Index = uint32(i + 1)
	}
	raw, err := EncodePoints(points)
	appMust(t, err)
	if len(raw) != MaxQueryPoints*36 || !bytes.Equal(raw[32:36], []byte{1, 0, 0, 0}) {
		t.Fatal("wrong wire format")
	}
	f.points = points
	_, err = f.light.VerifyCoins(points, f.query(t, 0), f.signed(t, f.successor, types.BlockIDFlagCommit))
	appMust(t, err)
	for _, batch := range [][]utxo.Outpoint{nil, append(points, utxo.Outpoint{}), {points[0], points[0]}} {
		if _, err := EncodePoints(batch); err == nil {
			t.Fatal("invalid client batch")
		}
	}
	for _, change := range []func(*abci.RequestQuery){
		func(r *abci.RequestQuery) { r.Path = "/state" },
		func(r *abci.RequestQuery) { r.Prove = false },
		func(r *abci.RequestQuery) { r.Height = -1 },
		func(r *abci.RequestQuery) { r.Height = 1 },
		func(r *abci.RequestQuery) { r.Height = 3 },
		func(r *abci.RequestQuery) { r.Data = nil },
		func(r *abci.RequestQuery) { r.Data = raw[:35] },
		func(r *abci.RequestQuery) { r.Data = append(raw, make([]byte, 36)...) },
		func(r *abci.RequestQuery) { r.Data = make([]byte, 72) },
	} {
		req := &abci.RequestQuery{Path: UTXOPath, Prove: true, Data: raw}
		change(req)
		got, err := f.app.Query(t.Context(), req)
		appMust(t, err)
		if got.Code == 0 || got.ProofOps != nil || len(got.Value) != 0 {
			t.Fatal("accepted invalid server query")
		}
	}
	req := &abci.RequestQuery{Path: UTXOPath, Prove: true, Data: raw}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := f.app.Query(ctx, req); err == nil || got != nil {
		t.Fatal("accepted canceled query")
	}
	empty := testApplication(t, filepath.Join(t.TempDir(), "empty.db"))
	for i := 0; i < 2; i++ {
		result, err := empty.Query(t.Context(), req)
		appMust(t, err)
		if result.Code == 0 {
			t.Fatal("exposed unconfirmed genesis")
		}
		_, init := appProfile(t)
		_, err = empty.InitChain(t.Context(), init)
		appMust(t, err)
	}
}

func (f walletFixture) altered(t *testing.T, change func(*types.Header)) *types.SignedHeader {
	t.Helper()
	h := f.successor.Header
	change(&h)
	b := &types.Block{Header: h, Data: f.successor.Data, LastCommit: f.successor.LastCommit}
	return f.signed(t, b, types.BlockIDFlagCommit)
}

func TestWalletHeaders(t *testing.T) {
	f := makeWallet(t)
	if _, err := NewLight(nil); err == nil {
		t.Fatal("missing manifest")
	}
	m := ledgerManifest(t)
	m[4] ^= 1
	other, err := NewLight(m)
	appMust(t, err)
	valid := f.signed(t, f.successor, types.BlockIDFlagCommit)
	if other.VerifyHeader(3, valid) == nil || f.light.VerifyHeader(4, valid) == nil {
		t.Fatal("accepted wrong chain or height")
	}
	for _, bad := range []*types.SignedHeader{nil, {}, {Header: valid.Header}, {Commit: valid.Commit}} {
		if f.light.VerifyHeader(3, bad) == nil {
			t.Fatal("accepted incomplete header")
		}
	}
	for _, change := range []func(*types.Commit){
		func(c *types.Commit) { c.Signatures[3].ValidatorAddress[0] ^= 1 },
		func(c *types.Commit) { c.Signatures[3].Signature[0] ^= 1 },
		func(c *types.Commit) { c.Signatures[0].Signature[0] ^= 1 },
		func(c *types.Commit) { c.Signatures[0] = types.NewCommitSigAbsent() },
		func(c *types.Commit) { c.Signatures[3].BlockIDFlag = types.BlockIDFlagAbsent },
		func(c *types.Commit) { c.Signatures = c.Signatures[:3] },
		func(c *types.Commit) { c.Round = -1 },
		func(c *types.Commit) { c.Height++ },
		func(c *types.Commit) { c.BlockID.PartSetHeader.Total++ },
	} {
		signed := f.signed(t, f.successor, types.BlockIDFlagNil)
		change(signed.Commit)
		if f.light.VerifyHeader(3, signed) == nil {
			t.Fatal("accepted inconsistent vote set")
		}
	}
	for _, change := range []func(*types.Header){
		func(h *types.Header) { h.AppHash = nil },
		func(h *types.Header) { h.ConsensusHash = make([]byte, 32) },
		func(h *types.Header) { h.NextValidatorsHash = make([]byte, 32) },
		func(h *types.Header) { h.ValidatorsHash = make([]byte, 32) },
		func(h *types.Header) { h.Version.App++ },
		func(h *types.Header) { h.ProposerAddress = make([]byte, 20) },
		func(h *types.Header) { h.Time = f.app.doc.GenesisTime },
		func(h *types.Header) { h.LastBlockID = types.BlockID{} },
	} {
		bad := f.altered(t, change)
		if f.light.VerifyHeader(3, bad) == nil {
			t.Fatal("accepted inconsistent signed header")
		}
	}
}

func TestWalletReceipt(t *testing.T) {
	f := makeWallet(t)
	// The embedded commit has all signatures. A different valid quorum
	// for the same full block ID must not invalidate the receipt.
	current := f.signed(t, f.current, types.BlockIDFlagAbsent)
	next := f.signed(t, f.successor, types.BlockIDFlagNil)
	txs := f.current.Txs
	makeResult := func(i int) *ctypes.ResultTx {
		tx := txs[i]
		return &ctypes.ResultTx{Hash: tx.Hash(), Height: 2, Index: uint32(i), Tx: bytes.Clone(tx), Proof: txs.Proof(i)}
	}
	for i, tx := range txs {
		hash := utxo.Hash(tx.Hash())
		appMust(t, f.light.VerifyReceipt(hash, makeResult(i), current, next))
	}
	// At index zero, counts three and four have the same inclusion path.
	// Only the signed results commitment distinguishes these counts.
	wrongCount := makeResult(0)
	wrongCount.Proof.Proof.Total = 4
	appMust(t, wrongCount.Proof.Validate(current.DataHash))
	if f.light.VerifyReceipt(utxo.Hash(txs[0].Hash()), wrongCount, current, next) == nil {
		t.Fatal("accepted incorrect transaction count with valid inclusion proof")
	}
	hash := utxo.Hash(txs[1].Hash())
	if f.light.VerifyReceipt(hash, nil, current, next) == nil ||
		f.light.VerifyReceipt(hash, makeResult(1), nil, next) == nil ||
		f.light.VerifyReceipt(hash, makeResult(1), current, nil) == nil ||
		f.light.VerifyReceipt(f.points[2].TxID, makeResult(2), current, next) == nil {
		t.Fatal("accepted incomplete receipt or output ID in place of transaction hash")
	}
	for _, change := range []func(*ctypes.ResultTx){
		func(r *ctypes.ResultTx) { r.Hash[0] ^= 1 },
		func(r *ctypes.ResultTx) { r.Height = math.MaxInt64 },
		func(r *ctypes.ResultTx) { r.Index = 0 },
		func(r *ctypes.ResultTx) { r.Tx[1] ^= 1 },
		func(r *ctypes.ResultTx) { r.TxResult.Code = 1 },
		func(r *ctypes.ResultTx) { r.TxResult.Info = "unexpected" },
		func(r *ctypes.ResultTx) { r.TxResult.Log = "unexpected" },
		func(r *ctypes.ResultTx) { r.TxResult.Events = []abci.Event{{Type: "unexpected"}} },
		func(r *ctypes.ResultTx) { r.TxResult.Codespace = "unexpected" },
		func(r *ctypes.ResultTx) { r.TxResult.Data = []byte{1} },
		func(r *ctypes.ResultTx) { r.TxResult.GasWanted = 1 },
		func(r *ctypes.ResultTx) { r.TxResult.GasUsed = 1 },
		func(r *ctypes.ResultTx) { r.Proof.Data = txs[0] },
		func(r *ctypes.ResultTx) { r.Proof.Proof.Index = 0 },
		func(r *ctypes.ResultTx) { r.Proof.Proof.Total = utxo.MaxBlockInputs + 1 },
		func(r *ctypes.ResultTx) { r.Proof.Proof.Aunts[0][1] ^= 1 },
		func(r *ctypes.ResultTx) { r.Proof.Proof.LeafHash = nil },
		func(r *ctypes.ResultTx) { r.Proof = types.TxProof{} },
	} {
		r := makeResult(1)
		change(r)
		if f.light.VerifyReceipt(hash, r, current, next) == nil {
			t.Fatal("accepted invalid receipt")
		}
	}
	for _, change := range []func(*types.Header){
		func(h *types.Header) { h.LastBlockID.PartSetHeader.Total++ },
		func(h *types.Header) { h.LastResultsHash = sm.TxResultsHash([]*abci.ExecTxResult{{}}) },
		func(h *types.Header) { h.Time = current.Time },
	} {
		bad := f.altered(t, change)
		appMust(t, f.light.VerifyHeader(3, bad))
		if f.light.VerifyReceipt(hash, makeResult(1), current, bad) == nil {
			t.Fatal("accepted unrelated signed successor")
		}
	}
}
