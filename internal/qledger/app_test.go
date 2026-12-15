package qledger

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func appMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func appProfile(t *testing.T) ([]byte, *abci.RequestInitChain) {
	t.Helper()
	doc, err := EngineGenesis(ledgerManifest(t))
	appMust(t, err)
	raw, err := cmtjson.MarshalIndent(doc, "", "  ")
	appMust(t, err)
	loaded, err := types.GenesisDocFromJSON(raw)
	appMust(t, err)
	vals := make([]*types.Validator, len(loaded.Validators))
	for i, val := range loaded.Validators {
		vals[i] = types.NewValidator(val.PubKey, val.Power)
	}
	params := loaded.ConsensusParams.ToProto()
	return raw, &abci.RequestInitChain{
		ChainId: loaded.ChainID, Time: loaded.GenesisTime, InitialHeight: loaded.InitialHeight, AppStateBytes: loaded.AppState, Validators: types.TM2PB.ValidatorUpdates(types.NewValidatorSet(vals)), ConsensusParams: &params,
	}
}

func testApplication(t *testing.T, path string) *Application {
	t.Helper()
	raw, _ := appProfile(t)
	a, err := OpenApplication(path, raw)
	appMust(t, err)
	t.Cleanup(func() { a.Close() })
	return a
}

func appRequest(a *Application, b Block) *abci.RequestFinalizeBlock {
	r := &abci.RequestFinalizeBlock{Height: b.Height, Hash: b.Hash[:], Time: b.Time, Txs: b.Transactions, NextValidatorsHash: bytes.Clone(a.setHash), ProposerAddress: bytes.Clone(a.doc.Validators[0].Address)}
	for _, vote := range b.Votes {
		r.DecidedLastCommit.Votes = append(r.DecidedLastCommit.Votes, abci.VoteInfo{Validator: abci.Validator{Address: vote.Address[:], Power: vote.Power}, BlockIdFlag: cmt.BlockIDFlag(vote.Flag)})
	}
	return r
}

func appProposal(r *abci.RequestFinalizeBlock) *abci.RequestProcessProposal {
	return &abci.RequestProcessProposal{Height: r.Height, Time: r.Time, Hash: r.Hash, Txs: r.Txs, ProposedLastCommit: r.DecidedLastCommit, NextValidatorsHash: r.NextValidatorsHash, ProposerAddress: r.ProposerAddress}
}

func TestAppGenesis(t *testing.T) {
	ctx := t.Context()
	p := filepath.Join(t.TempDir(), "ledger")
	raw, init := appProfile(t)
	for _, bad := range [][]byte{
		append([]byte(`{"initial_height":"1",`), raw[1:]...),
		append([]byte(`{"extra":1,`), raw[1:]...),
		bytes.Replace(raw, []byte("qnr2-"), []byte("qnr1-"), 1),
		bytes.Replace(raw, []byte("ml_dsa_65"), []byte("ed25519"), 1),
	} {
		if _, err := OpenApplication(p, bad); err == nil {
			t.Fatal("accepted mutated genesis")
		}
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("invalid profile wrote to disk")
	}
	a := testApplication(t, p)
	info, err := a.Info(ctx, nil)
	appMust(t, err)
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
		_, bad := appProfile(t)
		alter(bad)
		if _, err := a.InitChain(ctx, bad); !errors.Is(err, utxo.ErrGenesis) {
			t.Fatal(err)
		}
	}
	for range 2 {
		got, err := a.InitChain(ctx, init)
		appMust(t, err)
		if utxo.Hash(got.AppHash) != a.GenesisRoot() {
			t.Fatal("genesis root mismatch")
		}
		got.AppHash[0] ^= 1
		appMust(t, a.Close())
		a = testApplication(t, p)
		info, err := a.Info(ctx, nil)
		appMust(t, err)
		if utxo.Hash(info.LastBlockAppHash) != a.GenesisRoot() {
			t.Fatal("missing InitChain")
		}
	}
}

func TestAppProposalsAndReplay(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ledger")
	a := testApplication(t, path)
	_, init := appProfile(t)
	_, err := a.InitChain(ctx, init)
	appMust(t, err)
	reference := openFixture(t, filepath.Join(t.TempDir(), "reference"))
	mixed := prepareCut(t, reference)
	g := init.Time
	var first *abci.RequestFinalizeBlock
	for h := int64(1); h <= 3; h++ {
		state, root := a.Store().Tip()
		b := ledgerBlock(state, g.Add(time.Duration(h-1)*time.Second))
		if h == 3 {
			b = mixed
		}
		r := appRequest(a, b)
		if h == 1 {
			first = r
		}
		for _, mutate := range []func(*abci.RequestProcessProposal){
			func(p *abci.RequestProcessProposal) { p.ProposerAddress = nil },
			func(p *abci.RequestProcessProposal) { p.NextValidatorsHash = nil },
			func(p *abci.RequestProcessProposal) { p.Hash = nil },
			func(p *abci.RequestProcessProposal) { p.Time = init.Time.Add(-time.Second) },
			func(p *abci.RequestProcessProposal) { p.ProposedLastCommit.Round = -1 },
			func(p *abci.RequestProcessProposal) { p.Txs = [][]byte{{1}} },
		} {
			p := appProposal(r)
			mutate(p)
			res, err := a.ProcessProposal(ctx, p)
			appMust(t, err)
			if res.IsAccepted() {
				t.Fatal("accepted malformed proposal")
			}
		}
		if h > 1 {
			p := appProposal(appRequest(a, b))
			p.ProposedLastCommit.Votes[0].BlockIdFlag = cmt.BlockIDFlagNil
			p.ProposedLastCommit.Votes[1].BlockIdFlag = cmt.BlockIDFlagAbsent
			res, err := a.ProcessProposal(ctx, p)
			appMust(t, err)
			if res.IsAccepted() {
				t.Fatal("accepted insufficient quorum")
			}
		}
		for _, tx := range mixed.Transactions {
			result, err := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: tx})
			appMust(t, err)
			if (result.Code == 0) != (h == 3 || bytes.Equal(tx, mixed.Transactions[1])) {
				t.Fatal("wrong mempool decision", h)
			}
		}
		if h == 3 {
			claim, transfer := r.Txs[0], r.Txs[1]
			bad := bytes.Clone(transfer)
			bad[len(bad)-1] ^= 1
			req := &abci.RequestPrepareProposal{Height: h, MaxTxBytes: utxo.MaxBlockTxBytes, Txs: [][]byte{bad, claim, claim, transfer, transfer}}
			prep, err := a.PrepareProposal(ctx, req)
			appMust(t, err)
			if len(prep.Txs) != 2 || !bytes.Equal(prep.Txs[0], claim) || !bytes.Equal(prep.Txs[1], transfer) {
				t.Fatal("failed candidate selection")
			}
			req.Txs = [][]byte{claim}
			req.MaxTxBytes = int64(len(claim))
			prep, err = a.PrepareProposal(ctx, req)
			appMust(t, err)
			if len(prep.Txs) != 0 {
				t.Fatal("protobuf size budget ignored")
			}
		}
		res, err := a.ProcessProposal(ctx, appProposal(r))
		appMust(t, err)
		if !res.IsAccepted() {
			t.Fatal("reject", h)
		}
		preview, err := a.FinalizeBlock(ctx, r)
		appMust(t, err)
		if len(preview.TxResults) != len(r.Txs) {
			t.Fatal("missing receipts")
		}
		preview.AppHash[0] ^= 1
		info, err := a.Info(ctx, nil)
		appMust(t, err)
		if info.LastBlockHeight != h-1 || utxo.Hash(info.LastBlockAppHash) != root {
			t.Fatal("uncommitted state exposed")
		}
		if h == 3 {
			appMust(t, a.Close())
			a = testApplication(t, path)
			if _, got := a.Store().Tip(); got != root {
				t.Fatal("uncommitted state persisted")
			}
		}
		final, err := a.FinalizeBlock(ctx, r)
		appMust(t, err)
		// Reusing the caller's buffers must not change the published decision.
		r.Hash[0] ^= 1
		for _, raw := range r.Txs {
			raw[0] ^= 1
		}
		for range 2 {
			_, err = a.Commit(ctx, nil)
			appMust(t, err)
		}
		r.Hash[0] ^= 1
		for _, raw := range r.Txs {
			raw[0] ^= 1
		}
		appMust(t, a.Close())
		a = testApplication(t, path)
		st, got := a.Store().Tip()
		if got != utxo.Hash(final.AppHash) || st.height != h {
			t.Fatal("unexpected committed root", h)
		}
		for _, req := range []*abci.RequestFinalizeBlock{r, first} {
			historical, err := a.CheckDecision(req)
			appMust(t, err)
			retry, err := a.FinalizeBlock(ctx, req)
			appMust(t, err)
			if !bytes.Equal(retry.AppHash, historical.AppHash) || !bytes.Equal(sm.TxResultsHash(retry.TxResults), sm.TxResultsHash(historical.TxResults)) {
				t.Fatal("replay")
			}
			_, err = a.Commit(ctx, nil)
			appMust(t, err)
		}
		if _, current := a.Store().Tip(); current != got {
			t.Fatal("retry changed root")
		}
	}
	want, err := reference.Apply(mixed)
	appMust(t, err)
	if _, got := a.Store().Tip(); got != want {
		t.Fatal("different ledger and application roots")
	}
	for _, tx := range mixed.Transactions {
		result, err := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: tx})
		appMust(t, err)
		if result.Code == 0 {
			t.Fatal("admitted spent transaction")
		}
	}
	appMust(t, a.Store().Audit())
}

func TestAppDecisionConflicts(t *testing.T) {
	for _, committed := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "ledger")
		a := testApplication(t, path)
		_, init := appProfile(t)
		_, err := a.InitChain(t.Context(), init)
		appMust(t, err)
		s, _ := a.Store().Tip()
		r := appRequest(a, ledgerBlock(s, s.at))
		_, err = a.FinalizeBlock(t.Context(), r)
		appMust(t, err)
		if committed {
			_, err = a.Commit(t.Context(), nil)
			appMust(t, err)
		}
		r.ProposerAddress = a.doc.Validators[1].Address
		if _, err := a.FinalizeBlock(t.Context(), r); !errors.Is(err, utxo.ErrConflictingBlock) {
			t.Fatal(err)
		}
		select {
		case <-a.Failed():
		default:
			t.Fatal("no failure signal")
		}
		if _, err := a.Commit(t.Context(), nil); !errors.Is(err, utxo.ErrConflictingBlock) {
			t.Fatal(err)
		}
		if committed {
			appMust(t, a.Store().db.Update(func(tx *bolt.Tx) error {
				return tx.Bucket(decisions).Put(heightKey(1), make([]byte, 64))
			}))
			appMust(t, a.Close())
			raw, _ := appProfile(t)
			if _, err := OpenApplication(path, raw); err == nil {
				t.Fatal("accepted corrupt decision record")
			}
		}
	}
}

func TestAppCommitRejectsMismatchedPreview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	ctx := t.Context()
	a := testApplication(t, path)
	_, init := appProfile(t)
	_, err := a.InitChain(ctx, init)
	appMust(t, err)
	s, root := a.Store().Tip()
	req := appRequest(a, ledgerBlock(s, s.at))
	_, err = a.FinalizeBlock(ctx, req)
	appMust(t, err)
	// Inject an inconsistent prediction at the commit boundary.
	a.pending.next.root[0] ^= 1
	if _, err = a.Commit(ctx, nil); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal(err)
	}
	if _, err = a.Info(ctx, nil); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal(err)
	}
	appMust(t, a.Close())
	a = testApplication(t, path)
	if got, r := a.Store().Tip(); got.height != 0 || r != root {
		t.Fatal("failed commit advanced the tip")
	}
	_, err = a.FinalizeBlock(ctx, req)
	appMust(t, err)
	_, err = a.Commit(ctx, nil)
	appMust(t, err)
	appMust(t, a.Store().Audit())
}
