package qledger

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func packedApplication(t *testing.T, path string, f walletFixture, mode openMode) *Application {
	t.Helper()
	if mode == createHeightJournal {
		appMust(t, heightFixture(t, path).Close())
	} else {
		appMust(t, packedFixture(t, path, mode.resident()).Close())
	}
	a := testApplication(t, path)
	_, init := appProfile(t)
	_, err := a.InitChain(t.Context(), init)
	appMust(t, err)
	first := appRequest(a, Block{Height: 1, Time: init.Time, Hash: utxo.Hash(f.current.LastBlockID.Hash)})
	for _, block := range []*types.Block{nil, f.current} {
		req := first
		if block != nil {
			req = signedRequest(t, a, block)
		}
		want, err := f.app.CheckDecision(req)
		appMust(t, err)
		got, err := a.FinalizeBlock(t.Context(), req)
		appMust(t, err)
		if (a.pending.plan != nil) != mode.resident() {
			t.Fatal("unexpected tree plan", mode, req.Height)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatal("different execution", req.Height)
		}
		if _, err := a.CheckDecision(req); !errors.Is(err, utxo.ErrHeight) {
			t.Fatal("unpublished decision visible", err)
		}
		_, err = a.Commit(t.Context(), nil)
		appMust(t, err)
	}
	if encoded := a.store.tip.encoded; len(encoded) == 0 || encoded[0] != rowS2 || len(encoded) >= len(a.store.tip.row) {
		t.Fatal("expected a smaller compressed tip")
	}
	return a
}

func TestPackedApplication(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    openMode
		literal bool
	}{
		{"disk", createPacked, false},
		{"resident", createPackedResident, false},
		{"literal", createPackedResident, true},
		{"height", createHeightJournal, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := makeWallet(t)
			path := filepath.Join(t.TempDir(), "ledger")
			a := packedApplication(t, path, f, tc.mode)
			successor := f.signed(t, f.successor, types.BlockIDFlagCommit)
			req := signedRequest(t, a, f.current)
			for range 2 {
				matchApplications(t, f.app, a)
				matchResidentProof(t, f, a, 2)
				checkResidentLayout(t, a.Store(), tc.mode.resident())
				if !a.Store().PackedJournal() || a.Store().HeightJournal() != (tc.mode == createHeightJournal) {
					t.Fatal("unexpected packed journal layout")
				}
				for h := int64(0); h <= 2; h++ {
					expected, err := f.app.Store().HistoricalRoot(h)
					appMust(t, err)
					got, err := a.Store().HistoricalRoot(h)
					appMust(t, err)
					if got != expected {
						t.Fatal("historical root mismatch", h)
					}
				}
				_, err := a.FinalizeBlock(ctx, req)
				appMust(t, err)
				_, err = a.Commit(ctx, nil)
				appMust(t, err)
				appMust(t, a.Close())
				a = testApplication(t, path)
			}

			if tc.literal {
				// Replacing the tip with an equivalent literal still changes
				// the exact bytes that this open process pinned.
				row := a.store.tip.row
				literal := testEnvelope(rowLiteral, len(row), row)
				appMust(t, a.store.db.Update(func(tx *bolt.Tx) error {
					if tc.mode == createHeightJournal {
						return tx.Bucket(heightJournal).Bucket(heightKey(2)).Put(heightRow, literal)
					}
					return tx.Bucket(packedJournal).Put(heightKey(2), literal)
				}))
				if _, err := a.store.HistoricalRoot(2); !errors.Is(err, errStore) || !errors.Is(a.store.Audit(), errStore) {
					t.Fatal("accepted a different physical tip")
				}
				appMust(t, a.Close())
				a = testApplication(t, path)
				if !bytes.Equal(literal, a.store.tip.encoded) {
					t.Fatal("reopening changed the stored representation")
				}
			}
			appMust(t, a.store.Audit())
			_, err := a.CheckDecision(req)
			appMust(t, err)
			for _, paged := range []bool{false, true} {
				dir := t.TempDir()
				file, reference := filepath.Join(dir, "packed"), filepath.Join(dir, "plain")
				export, control := a.ExportSnapshot, f.app.ExportSnapshot
				if paged {
					export, control = a.ExportPagedSnapshot, f.app.ExportPagedSnapshot
				}
				pin, err := export(file, successor)
				appMust(t, err)
				want, err := control(reference, successor)
				appMust(t, err)
				if pin != want {
					t.Fatal("packed journal changed snapshot bytes")
				}
				raw, _ := appProfile(t)
				dest := file + ".db"
				appMust(t, RestoreSnapshot(dest, raw, file, pin))
				restored := openRestored(t, dest, pin)
				if restored.Store().PackedJournal() || restored.Store().HeightJournal() || restored.Store().ResidentIndex() {
					t.Fatal("inherited a local storage profile")
				}
				matchApplications(t, a, restored)
				appMust(t, restored.Close())
			}
			applyBoth(t, f.app, a, f.successor)
			headers := []*types.SignedHeader{f.signed(t, f.current, types.BlockIDFlagCommit), successor}
			for _, paged := range []bool{false, true} {
				window, control := a.SnapshotWindow, f.app.SnapshotWindow
				if paged {
					window, control = a.PagedSnapshotWindow, f.app.PagedSnapshotWindow
				}
				w, err := window(ctx, headers)
				appMust(t, err)
				want, err := control(ctx, headers)
				appMust(t, err)
				if !reflect.DeepEqual(w, want) {
					t.Fatal("window used physical byte counts")
				}
			}
			_, err = a.CheckDecision(req)
			appMust(t, err)
			req.ProposerAddress = a.doc.Validators[1].Address
			if _, err := a.FinalizeBlock(ctx, req); !errors.Is(err, utxo.ErrConflictingBlock) {
				t.Fatal("accepted a conflicting decision", err)
			}
			appMust(t, a.Close())
			matchApplications(t, f.app, testApplication(t, path))
		})
	}
}

func TestPackedRollback(t *testing.T) {
	t.Run("root", func(t *testing.T) {
		checkPackedRollback(t, func(p *preview) { p.next.root[0] ^= 1 })
	})
	t.Run("changed edit", func(t *testing.T) {
		checkPackedRollback(t, func(p *preview) { p.changes["H"][0] ^= 1 })
	})
}

func checkPackedRollback(t *testing.T, alter func(*preview)) {
	t.Helper()
	f := makeWallet(t)
	path := filepath.Join(t.TempDir(), "ledger")
	a := packedApplication(t, path, f, createPackedResident)
	req := signedRequest(t, a, f.successor)
	_, err := a.FinalizeBlock(t.Context(), req)
	appMust(t, err)
	alter(a.pending)
	if _, err = a.Commit(t.Context(), nil); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal("expected uncertainty", err)
	}
	if _, err = a.Store().HistoricalRoot(2); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal("served an uncertain decision", err)
	}
	appMust(t, a.Close())
	a = testApplication(t, path)
	matchApplications(t, f.app, a)
	applyBoth(t, f.app, a, f.successor)
	appMust(t, a.Close())
	if _, err = CreatePacked(path, ledgerManifest(t), false); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote a packed application", err)
	}
}

func TestPackedDecisionWriteRollback(t *testing.T) {
	for _, tc := range []struct {
		mode          openMode
		beforePreview bool
	}{
		{createPacked, false}, {createPackedResident, false}, {createHeightJournal, false},
		{createPackedResident, true}, {createHeightJournal, true},
	} {
		f := makeWallet(t)
		path := filepath.Join(t.TempDir(), "ledger")
		a := packedApplication(t, path, f, tc.mode)
		req := signedRequest(t, a, f.successor)
		key := heightKey(req.Height)
		// Get on a nested bucket returns nil. Put on the same key fails
		// after staging. Install it before preview to exercise the plan
		// and after preview to exercise the stale snapshot fallback.
		occupy := func() {
			appMust(t, a.store.db.Update(func(tx *bolt.Tx) error {
				_, err := tx.Bucket(decisions).CreateBucket(key)
				return err
			}))
		}
		if tc.beforePreview {
			occupy()
		}
		_, err := a.FinalizeBlock(t.Context(), req)
		appMust(t, err)
		if !tc.beforePreview {
			occupy()
		}
		_, err = a.Commit(t.Context(), nil)
		if !errors.Is(err, utxo.ErrCommitUncertain) || !errors.Is(err, bolt.ErrIncompatibleValue) {
			t.Fatal("expected a failed decision write", err)
		}
		appMust(t, a.store.db.Update(func(tx *bolt.Tx) error {
			j, err := journalFor(tx)
			if err != nil {
				return err
			}
			if j.Get(key) != nil || j.Bucket.Bucket(key) != nil {
				t.Fatal("partial journal write survived rollback")
			}
			return tx.Bucket(decisions).DeleteBucket(key)
		}))
		appMust(t, a.Close())
		a = testApplication(t, path)
		matchApplications(t, f.app, a)
		applyBoth(t, f.app, a, f.successor)
		_, err = a.FinalizeBlock(t.Context(), req)
		appMust(t, err)
		_, err = a.Commit(t.Context(), nil)
		appMust(t, err)
		appMust(t, a.Close())
		matchApplications(t, f.app, testApplication(t, path))
	}
}

func TestPackedDecisionCoverage(t *testing.T) {
	for _, kind := range []string{"genesis", "gap", "extra", "duplicate key prefix", "wrong fingerprint", "short"} {
		t.Run(kind, func(t *testing.T) {
			f := makeWallet(t)
			path := filepath.Join(t.TempDir(), "ledger")
			a := packedApplication(t, path, f, createPackedResident)
			appMust(t, a.store.db.Update(func(tx *bolt.Tx) error {
				idx := tx.Bucket(decisions)
				entry := bytes.Clone(idx.Get(heightKey(2)))
				switch kind {
				case "genesis":
					return idx.Delete(heightKey(0))
				case "gap":
					return idx.Delete(heightKey(1))
				case "extra":
					return idx.Put(heightKey(3), entry)
				case "duplicate key prefix":
					return idx.Put(append(heightKey(1), 0), entry)
				case "wrong fingerprint":
					entry[40] ^= 1
					return idx.Put(heightKey(2), entry)
				default:
					return idx.Put(heightKey(1), entry[:1])
				}
			}))
			if !errors.Is(a.store.Audit(), errStore) {
				t.Fatal("audit accepted incomplete decision coverage")
			}
			appMust(t, a.Close())
			if reopened, err := Open(path, ledgerManifest(t)); err == nil {
				reopened.Close()
				t.Fatal("opened a ledger with inconsistent decisions")
			}
		})
	}
}
