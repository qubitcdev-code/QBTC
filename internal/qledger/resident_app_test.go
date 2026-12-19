package qledger

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

// Replay the same height-one ABCI request as the signed disk fixture.
// The signed second block then spends one grant three times in sequence.
func residentFirst(t *testing.T, path string, f walletFixture) *Application {
	t.Helper()
	appMust(t, residentFixture(t, path).Close())
	a := testApplication(t, path)
	_, init := appProfile(t)
	_, err := a.InitChain(t.Context(), init)
	appMust(t, err)
	first := appRequest(a, Block{Height: 1, Time: init.Time, Hash: utxo.Hash(f.current.LastBlockID.Hash)})
	want, err := f.app.CheckDecision(first)
	appMust(t, err)
	got, err := a.FinalizeBlock(t.Context(), first)
	appMust(t, err)
	if !reflect.DeepEqual(got, want) {
		t.Fatal("different first decision")
	}
	_, err = a.Commit(t.Context(), nil)
	appMust(t, err)
	checkResidentLayout(t, a.Store(), true)
	return a
}

func TestReplicaRequiresDecisions(t *testing.T) {
	for name, create := range map[string]func(string, []byte) (*Store, error){
		"paths": Open, "resident": CreateResident,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger.db")
			m := ledgerManifest(t)
			s, err := create(path, m)
			appMust(t, err)
			appMust(t, s.Close())
			a := testApplication(t, path)
			_, init := appProfile(t)
			_, err = a.InitChain(t.Context(), init)
			appMust(t, err)
			s = a.Store()
			state, root := s.Tip()
			b := ledgerBlock(state, state.at)
			if _, err := s.Apply(b); err == nil {
				t.Fatal("direct write bypassed application decision")
			}
			if st, got := s.Tip(); got != root || st.Height() != 0 {
				t.Fatal("rejected direct write changed the tip")
			}
			_, err = a.FinalizeBlock(t.Context(), appRequest(a, b))
			appMust(t, err)
			_, err = a.Commit(t.Context(), nil)
			appMust(t, err)
			appMust(t, a.Close())
			s, err = OpenReplica(path, m, utxo.Hash{})
			appMust(t, err)
			t.Cleanup(func() { s.Close() })
			state, root = s.Tip()
			if state.Height() != 1 || s.ResidentIndex() != (name == "resident") {
				t.Fatal("wrong reopened replica")
			}
			if got, err := s.Apply(b); err != nil || got != root {
				t.Fatal("matching replay failed", err)
			}
			if _, err := s.Apply(ledgerBlock(state, state.at.Add(time.Second))); err == nil {
				t.Fatal("reopened replica accepted direct writes")
			}
			appMust(t, s.db.Update(func(tx *bolt.Tx) error { return tx.DeleteBucket(decisions) }))
			if s.Audit() == nil {
				t.Fatal("lost decision index went undetected")
			}
			if _, err := s.HistoricalRoot(1); err == nil {
				t.Fatal("served a checkpoint after index loss")
			}
			appMust(t, s.Close())
			if broken, err := OpenReplica(path, m, utxo.Hash{}); err == nil {
				broken.Close()
				t.Fatal("accepted a non-application replica")
			}
		})
	}
}

func residentFair(t *testing.T, path string) *Application {
	t.Helper()
	raw, _ := appProfile(t)
	a, err := OpenFairApplication(path, raw)
	appMust(t, err)
	t.Cleanup(func() { a.Close() })
	checkResidentLayout(t, a.Store(), true)
	return a
}

// Compare the entire ordered ABCI response and verify both membership
// and absence against the independently signed successor.
func matchResidentProof(t *testing.T, f walletFixture, a *Application, height int64) {
	t.Helper()
	want, next := f.before, f.current
	if height == 2 {
		want, next = f.after, f.successor
	}
	got := (walletFixture{app: a, points: f.points}).query(t, height)
	left, err := want.Marshal()
	appMust(t, err)
	right, err := got.Marshal()
	appMust(t, err)
	if !bytes.Equal(left, right) {
		t.Fatal("different proof bytes", height)
	}
	coins, err := f.light.VerifyCoins(f.points, got, f.signed(t, next, types.BlockIDFlagCommit))
	appMust(t, err)
	if coins[1] != nil || (height == 1 && (coins[0] == nil || coins[2] != nil)) ||
		(height == 2 && (coins[0] != nil || coins[2] == nil || coins[2].Value.String() != "84")) {
		t.Fatal("spent, intermediate or final coin disagreement", height)
	}
}

func TestResidentABCIPublication(t *testing.T) {
	ctx := t.Context()
	f := makeWallet(t)
	path := filepath.Join(t.TempDir(), "resident")
	a := residentFirst(t, path, f)
	req := signedRequest(t, a, f.current)
	want, err := f.app.CheckDecision(req)
	appMust(t, err)
	prior := committedRows(t, a.Store())
	preview := func() {
		t.Helper()
		final, err := a.FinalizeBlock(ctx, req)
		appMust(t, err)
		if !reflect.DeepEqual(final, want) || !maps.Equal(prior, committedRows(t, a.Store())) {
			t.Fatal("incorrect or prematurely published preview")
		}
		final.AppHash[0] ^= 1
		matchResidentProof(t, f, a, 1)
		if _, err := a.CheckDecision(req); !errors.Is(err, utxo.ErrHeight) {
			t.Fatal("pending decision became readable", err)
		}
	}
	preview()
	appMust(t, a.Close())
	if a.pending != nil || a.Store().ResidentIndex() {
		t.Fatal("closed preview retained the resident index")
	}
	if _, err := a.FinalizeBlock(ctx, req); err == nil {
		t.Fatal("closed application reused a pending response")
	}

	a = residentFair(t, path)
	check, err := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: req.Txs[0]})
	appMust(t, err)
	if check.Code != 0 {
		t.Fatal("valid spend rejected")
	}
	prepared, err := a.PrepareProposal(ctx, &abci.RequestPrepareProposal{Height: 2, Txs: req.Txs, MaxTxBytes: utxo.MaxBlockTxBytes})
	appMust(t, err)
	if !reflect.DeepEqual(prepared.Txs, req.Txs) {
		t.Fatal("proposal changed dependent payments")
	}
	accepted, err := a.ProcessProposal(ctx, appProposal(req))
	appMust(t, err)
	if !accepted.IsAccepted() {
		t.Fatal("proposal rejected")
	}
	preview()
	// Reject after staging raw records and nodes. Rollback must keep both
	// views at height one, including the decision index and proof paths.
	a.pending.next.root[0] ^= 1
	if _, err := a.Commit(ctx, nil); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal("accepted an inconsistent preview", err)
	}
	if _, err := a.Info(ctx, nil); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal("served an uncertain checkpoint", err)
	}
	s := a.Store()
	checkResidentLayout(t, s, true)
	if !maps.Equal(prior, committedRows(t, s)) {
		t.Fatal("failed commit published records or a decision")
	}
	appMust(t, s.db.View(func(tx *bolt.Tx) error {
		root, err := s.tip.state.index.Audit(tx)
		if err != nil || root != s.tip.root {
			return errStore
		}
		return nil
	}))
	appMust(t, a.Close())
	if a.pending != nil || s.ResidentIndex() {
		t.Fatal("failed commit retained a closed index")
	}
	a = testApplication(t, path)
	preview()
	_, err = a.Commit(ctx, nil)
	appMust(t, err)
	matchResidentProof(t, f, a, 2)
	compareResidentStore(t, f.app.Store(), a.Store())
	appMust(t, a.Close())

	a = residentFair(t, path)
	for range 2 {
		again, err := a.FinalizeBlock(ctx, req)
		appMust(t, err)
		if !reflect.DeepEqual(again, want) {
			t.Fatal("replayed a different decision")
		}
		_, err = a.Commit(ctx, nil)
		appMust(t, err)
	}
	matchResidentProof(t, f, a, 2)
	compareResidentStore(t, f.app.Store(), a.Store())
	// Same execution input, different ABCI identity.
	req.ProposerAddress = a.doc.Validators[1].Address
	if _, err := a.CheckDecision(req); !errors.Is(err, utxo.ErrConflictingBlock) {
		t.Fatal("accepted conflicting metadata", err)
	}
	if _, err := a.FinalizeBlock(ctx, req); !errors.Is(err, utxo.ErrConflictingBlock) {
		t.Fatal("accepted conflicting replay", err)
	}
	if !maps.Equal(committedRows(t, f.app.Store()), committedRows(t, a.Store())) {
		t.Fatal("conflict changed storage")
	}
}

func TestResidentProofAndSpendRequireDurableRecord(t *testing.T) {
	f := makeWallet(t)
	a := residentFirst(t, filepath.Join(t.TempDir(), "resident"), f)
	s := a.Store()
	state, root := s.Tip()
	point := f.points[0]
	coin, err := s.Lookup(point)
	appMust(t, err)
	// Sign for a different but well-formed amount. Neither proof nor
	// transaction validation may accept a raw value under a stale root.
	coin.Value = utxo.AmountFromUint64(99)
	spend, _ := signLedger(t, state, point, coin, 8)
	appMust(t, s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("qnr2.tree.data")).Put(coinKey(point), coin.encode())
	}))
	ctx := t.Context()
	points, err := EncodePoints(f.points)
	appMust(t, err)
	if proof, err := a.Query(ctx, &abci.RequestQuery{Path: UTXOPath, Data: points, Prove: true}); err == nil || proof != nil {
		t.Fatal("served a corrupted value")
	}
	if result, err := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: spend}); err == nil && result.Code == 0 {
		t.Fatal("admitted a mismatched spend")
	}
	req := appRequest(a, ledgerBlock(state, state.at.Add(time.Second), spend))
	if result, err := a.ProcessProposal(ctx, appProposal(req)); err == nil && result.IsAccepted() {
		t.Fatal("accepted a mismatched spend")
	}
	if _, err := a.FinalizeBlock(ctx, req); err == nil {
		t.Fatal("finalized a mismatched spend")
	}
	if _, after := s.Tip(); after != root {
		t.Fatal("published a new root after data corruption")
	}
}

func TestResidentPortableSnapshot(t *testing.T) {
	ctx := t.Context()
	f := makeWallet(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "resident")
	a := residentFirst(t, path, f)
	_, err := a.FinalizeBlock(ctx, signedRequest(t, a, f.current))
	appMust(t, err)
	_, err = a.Commit(ctx, nil)
	appMust(t, err)
	signed := f.signed(t, f.successor, types.BlockIDFlagCommit)
	file := filepath.Join(dir, "resident.snap")
	pin, err := a.ExportSnapshot(file, signed)
	appMust(t, err)
	control, err := f.app.ExportSnapshot(filepath.Join(dir, "paths.snap"), signed)
	appMust(t, err)
	if pin != control {
		t.Fatal("layout changed the portable snapshot bytes")
	}
	restoredPath := filepath.Join(dir, "restored")
	raw, _ := appProfile(t)
	appMust(t, RestoreSnapshot(restoredPath, raw, file, pin))
	for _, wrong := range []utxo.Hash{{}, {1}} {
		if invalid, err := OpenReplica(restoredPath, ledgerManifest(t), wrong); err == nil {
			invalid.Close()
			t.Fatal("accepted a restored replica without its snapshot pin")
		}
	}
	replica, err := OpenReplica(restoredPath, ledgerManifest(t), pin)
	appMust(t, err)
	if replica.ResidentIndex() {
		t.Fatal("portable replica inherited the source index profile")
	}
	appMust(t, replica.Close())
	restored := openRestored(t, restoredPath, pin)
	checkResidentLayout(t, restored.Store(), false)
	matchApplications(t, a, restored)
	matchResidentProof(t, f, restored, 2)
	applyBoth(t, a, restored, f.successor)
	state, _ := a.Store().Tip()
	coin, err := a.Store().Lookup(f.points[2])
	appMust(t, err)
	spend, point := signLedger(t, state, f.points[2], coin, 8)
	fourth := snapshotNext(t, a, f.successor, spend)
	applyBoth(t, a, restored, fourth)
	fifth := snapshotNext(t, a, fourth)
	next := f.signed(t, fifth, types.BlockIDFlagNil)
	renewed, err := a.ExportSnapshot(filepath.Join(dir, "renewed.snap"), next)
	appMust(t, err)
	other, err := restored.ExportSnapshot(filepath.Join(dir, "restored.snap"), next)
	appMust(t, err)
	historical, err := a.ExportSnapshot(filepath.Join(dir, "historical.snap"), signed)
	appMust(t, err)
	if renewed != other || historical != pin {
		t.Fatal("different historical or renewed snapshot")
	}
	// The independently pinned wallet replay uses a separate disk tree.
	follower, _, err := FollowSnapshot(file, ledgerManifest(t), pin)
	appMust(t, err)
	defer follower.Close()
	_, err = follower.Advance(ctx, f.successor, f.signed(t, fourth, types.BlockIDFlagCommit))
	appMust(t, err)
	changes, err := follower.Advance(ctx, fourth, next)
	appMust(t, err)
	want, err := a.Store().Lookup(point)
	appMust(t, err)
	if len(changes) != 2 || follower.state.height != 4 || !bytes.Equal(follower.state.header(), a.store.tip.state.header()) {
		t.Fatal("independent replay disagreed")
	}
	for _, edit := range changes {
		if (edit.Spent && edit.Point != f.points[2]) || (!edit.Spent && (edit.Point != point || edit.Coin != want)) {
			t.Fatal("wrong live index delta")
		}
	}
	appMust(t, restored.Close())
	restored = openRestored(t, restoredPath, pin)
	checkResidentLayout(t, restored.Store(), false)
	matchApplications(t, a, restored)
	// Even a valid raw tree may not override the snapshot storage profile.
	appMust(t, restored.Store().db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket([]byte("qnr2.tree.paths")); err != nil {
			return err
		}
		return tx.Bucket([]byte("qnr2.tree.meta")).Put([]byte("layout"), []byte("resident/1"))
	}))
	appMust(t, restored.Close())
	if invalid, err := OpenSnapshotApplication(restoredPath, raw, pin); err == nil {
		invalid.Close()
		t.Fatal("accepted a resident profile for a portable restore")
	}
	// A correct tree and journal do not replace missing decision history.
	appMust(t, a.Store().db.Update(func(tx *bolt.Tx) error { return tx.Bucket(decisions).Delete(heightKey(3)) }))
	if err := a.Store().Audit(); err == nil {
		t.Fatal("audit accepted a partial decision index")
	}
	badFile := filepath.Join(dir, "bad.snap")
	if _, err := a.ExportSnapshot(badFile, next); err == nil {
		t.Fatal("exported an incomplete decision index")
	}
	if _, err := os.Stat(badFile); !os.IsNotExist(err) {
		t.Fatal("failed export published a file")
	}
	appMust(t, a.Close())
	if invalid, err := Open(path, ledgerManifest(t)); err == nil {
		invalid.Close()
		t.Fatal("ordinary store accepted a partial decision index")
	}
	for _, open := range []func(string, []byte) (*Application, error){OpenApplication, OpenFairApplication} {
		if invalid, err := open(path, raw); err == nil {
			invalid.Close()
			t.Fatal("reopened with missing decision history")
		}
	}
}
