package nativelab

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	engine "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

func profile(t *testing.T) ([]byte, *abci.RequestInitChain) {
	t.Helper()
	v, _ := fixture(t)
	doc, err := EngineGenesis(decode(t, v.Manifest))
	must(t, err)
	raw, err := cmtjson.MarshalIndent(doc, "", "  ")
	must(t, err)
	loaded, err := types.GenesisDocFromJSON(raw)
	must(t, err)
	vals := make([]*types.Validator, len(loaded.Validators))
	for i, val := range loaded.Validators {
		vals[i] = types.NewValidator(val.PubKey, val.Power)
	}
	params := loaded.ConsensusParams.ToProto()
	return raw, &abci.RequestInitChain{ChainId: loaded.ChainID, Time: loaded.GenesisTime, InitialHeight: loaded.InitialHeight, AppStateBytes: loaded.AppState, Validators: types.TM2PB.ValidatorUpdates(types.NewValidatorSet(vals)), ConsensusParams: &params}
}

func application(t *testing.T, path string) *Application {
	t.Helper()
	raw, _ := profile(t)
	a, err := OpenApplication(path, raw)
	must(t, err)
	return a
}

func TestEngineBinding(t *testing.T) {
	ctx := t.Context()
	raw, init := profile(t)
	path := filepath.Join(t.TempDir(), "ledger")
	for _, bad := range [][]byte{
		append([]byte(`{"initial_height":"1",`), raw[1:]...),
		append([]byte(`{"extra":1,`), raw[1:]...),
		bytes.Replace(raw, []byte("qnr1-"), []byte("qal1-"), 1),
		bytes.Replace(raw, []byte("ml_dsa_65"), []byte("ed25519"), 1),
	} {
		if _, err := OpenApplication(path, bad); err == nil {
			t.Fatal("accepted foreign engine profile")
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("foreign profile touched database")
	}
	a := application(t, path)
	defer a.Close()
	info, err := a.Info(ctx, nil)
	must(t, err)
	if info.AppVersion != AppVersion || info.LastBlockHeight != 0 || len(info.LastBlockAppHash) != 0 {
		t.Fatal(info)
	}
	for _, alter := range []func(*abci.RequestInitChain){
		func(r *abci.RequestInitChain) { r.Time = r.Time.Add(time.Second) },
		func(r *abci.RequestInitChain) { r.ChainId += "x" },
		func(r *abci.RequestInitChain) { r.ConsensusParams.Version.App++ },
		func(r *abci.RequestInitChain) { r.Validators[0].Power++ },
		func(r *abci.RequestInitChain) { r.AppStateBytes = nil },
	} {
		_, bad := profile(t)
		alter(bad)
		if _, err := a.InitChain(ctx, bad); !errors.Is(err, utxo.ErrGenesis) {
			t.Fatal(err)
		}
	}
	for range 2 {
		got, err := a.InitChain(ctx, init)
		must(t, err)
		hash := a.store.genesis.AppHash()
		if !bytes.Equal(got.AppHash, hash[:]) {
			t.Fatal("genesis hash")
		}
	}
}

func proposal(r *abci.RequestFinalizeBlock) *abci.RequestProcessProposal {
	return &abci.RequestProcessProposal{Height: r.Height, Time: r.Time, ProposedLastCommit: r.DecidedLastCommit, Hash: r.Hash, Txs: r.Txs, NextValidatorsHash: r.NextValidatorsHash, ProposerAddress: r.ProposerAddress}
}

func TestNativeABCIHistory(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ledger")
	a := application(t, path)
	_, init := profile(t)
	_, err := a.InitChain(ctx, init)
	must(t, err)
	var expected struct {
		States []struct {
			Request string `json:"request_sha256"`
			App     string `json:"app_hash"`
			Results string `json:"results_hash"`
		}
	}
	raw, err := os.ReadFile("../../docs/protocol/testdata/native-v1/vectors.json")
	must(t, err)
	must(t, json.Unmarshal(raw, &expected))
	v, _ := fixture(t)
	for h := 1; h <= 3; h++ {
		req := request(t, a.store, h)
		encoded, err := req.Marshal()
		must(t, err)
		want := expected.States[h]
		if fmt.Sprintf("%x", sha256.Sum256(encoded)) != want.Request {
			t.Fatal("request fingerprint", h)
		}
		if h == 2 {
			bad := proposal(req)
			bad.ProposedLastCommit.Votes[0].BlockIdFlag = cmt.BlockIDFlagNil
			res, err := a.ProcessProposal(ctx, bad)
			must(t, err)
			if res.Status != abci.ResponseProcessProposal_REJECT {
				t.Fatal("accepted insufficient votes")
			}
			req = request(t, a.store, h)
		}
		reward := decode(t, v.Reward.Raw)
		check, err := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: reward})
		must(t, err)
		if (check.Code == 0) != (h == 3) {
			t.Fatal("reward maturity", h)
		}
		wrong := decode(t, v.Wrong.Raw)
		candidates := [][]byte{wrong, reward}
		candidates = append(candidates, req.Txs...)
		candidates = append(candidates, req.Txs...)
		prep, err := a.PrepareProposal(ctx, &abci.RequestPrepareProposal{Height: int64(h), MaxTxBytes: utxo.MaxBlockTxBytes, Txs: candidates})
		must(t, err)
		if len(prep.Txs) != len(req.Txs) || len(req.Txs) > 0 && !bytes.Equal(prep.Txs[0], req.Txs[0]) {
			t.Fatal("selection", h)
		}
		if h == 1 {
			small, err := a.PrepareProposal(ctx, &abci.RequestPrepareProposal{Height: 1, MaxTxBytes: int64(len(req.Txs[0])), Txs: req.Txs})
			must(t, err)
			if len(small.Txs) != 0 {
				t.Fatal("exceeded protobuf byte budget")
			}
		}
		bad := proposal(req)
		bad.Txs = candidates
		result, err := a.ProcessProposal(ctx, bad)
		must(t, err)
		if result.Status != abci.ResponseProcessProposal_REJECT {
			t.Fatal("invalid proposal")
		}
		result, err = a.ProcessProposal(ctx, proposal(req))
		must(t, err)
		if !result.IsAccepted() {
			t.Fatal("valid proposal rejected", h)
		}
		for range 2 {
			res, err := a.FinalizeBlock(ctx, req)
			must(t, err)
			if !bytes.Equal(res.AppHash, decode(t, want.App)) || !bytes.Equal(engine.TxResultsHash(res.TxResults), decode(t, want.Results)) {
				t.Fatal("result mismatch", h)
			}
			info, err := a.Info(ctx, nil)
			must(t, err)
			if info.LastBlockHeight != int64(h-1) || !bytes.Equal(info.LastBlockAppHash, decode(t, expected.States[h-1].App)) {
				t.Fatal("pending state exposed")
			}
		}
		for range 2 {
			_, err := a.Commit(ctx, nil)
			must(t, err)
		}
		must(t, a.Close())
		a = application(t, path)
		verifyState(t, a.store, h)
		_, err = a.FinalizeBlock(ctx, req)
		must(t, err)
		_, err = a.Commit(ctx, nil)
		must(t, err)
		verifyState(t, a.store, h)
		if h > 1 {
			reply, err := a.FinalizeBlock(ctx, request(t, a.store, h-1))
			must(t, err)
			old := expected.States[h-1]
			if !bytes.Equal(reply.AppHash, decode(t, old.App)) || !bytes.Equal(engine.TxResultsHash(reply.TxResults), decode(t, old.Results)) {
				t.Fatal("wrong historical response")
			}
			_, err = a.Commit(ctx, nil)
			must(t, err)
			verifyState(t, a.store, h)
		}
	}
	must(t, a.Close())
}

func TestConflictingDecisionHalts(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ledger")
	a := application(t, path)
	_, init := profile(t)
	_, err := a.InitChain(ctx, init)
	must(t, err)
	req := request(t, a.store, 1)
	_, err = a.FinalizeBlock(ctx, req)
	must(t, err)
	req.Time = req.Time.Add(time.Nanosecond)
	if _, err = a.FinalizeBlock(ctx, req); !errors.Is(err, errConflict) {
		t.Fatal(err)
	}
	select {
	case <-a.Failed():
	default:
		t.Fatal("missing halt signal")
	}
	if _, err = a.Commit(ctx, nil); !errors.Is(err, errConflict) {
		t.Fatal(err)
	}
	must(t, a.Close())
	a = application(t, path)
	defer a.Close()
	verifyState(t, a.store, 0)
}

func TestPrepareSkipsFailedTransfersWithoutChargingBudget(t *testing.T) {
	ctx := t.Context()
	a := application(t, filepath.Join(t.TempDir(), "ledger"))
	defer a.Close()
	_, init := profile(t)
	_, err := a.InitChain(ctx, init)
	must(t, err)
	v, g := fixture(t)
	point := utxo.Outpoint{TxID: digest("grant", g.network[:], le.AppendUint32(nil, 0))}
	// This valid signature consumes the input on a trial copy before its
	// zero fee is rejected. The following valid transfer still needs it.
	invalid := signed(t, g, []utxo.Outpoint{point}, []uint64{100}, 1, false)
	valid := decode(t, v.Transfer.Raw)
	conflict := signed(t, g, []utxo.Outpoint{point}, []uint64{99}, 1, false)
	next, err := g.Apply(block(t, v, g, 1))
	must(t, err)
	pay := utxo.Outpoint{TxID: utxo.Hash(decode(t, v.Transfer.ID))}
	child := signed(t, next, []utxo.Outpoint{pay}, []uint64{97}, 2, false)
	check, err := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: child})
	must(t, err)
	if check.Code == 0 {
		t.Fatal("unconfirmed input admitted")
	}
	size := types.ComputeProtoSizeForTxs([]types.Tx{valid, child})
	prep, err := a.PrepareProposal(ctx, &abci.RequestPrepareProposal{Height: 1, MaxTxBytes: size, Txs: [][]byte{invalid, valid, conflict, child}})
	must(t, err)
	if len(prep.Txs) != 2 || !bytes.Equal(prep.Txs[0], valid) || !bytes.Equal(prep.Txs[1], child) {
		t.Fatal("wrong proposal prefix")
	}
	r := request(t, a.store, 1)
	r.Txs = prep.Txs
	res, err := a.ProcessProposal(ctx, proposal(r))
	must(t, err)
	if !res.IsAccepted() {
		t.Fatal("ordered same-block transfer rejected")
	}
	r.Txs = [][]byte{valid, conflict}
	res, err = a.ProcessProposal(ctx, proposal(r))
	must(t, err)
	if res.Status != abci.ResponseProcessProposal_REJECT {
		t.Fatal("conflicting transfer accepted")
	}
	verifyState(t, a.store, 0)
}
