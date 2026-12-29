package qledger

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func TestPackedWriterSettings(t *testing.T) {
	for _, mode := range []openMode{openOrCreate, createResident, createPacked, createPackedResident, createHeightJournal} {
		path := filepath.Join(t.TempDir(), "ledger")
		s, err := openStore(path, ledgerManifest(t), utxo.Hash{}, mode)
		appMust(t, err)
		want := s.db.AllocSize
		appMust(t, s.Close())
		if mode.packed() && mode.resident() {
			want = 32 << 20
		}
		check := func(a *Application) {
			t.Helper()
			db := a.store.db
			if db.AllocSize != want || db.NoSync || db.NoGrowSync || db.NoFreelistSync {
				t.Fatalf("unexpected writer settings in mode %d", mode)
			}
		}
		a := testApplication(t, path)
		check(a)
		_, init := appProfile(t)
		_, err = a.InitChain(t.Context(), init)
		appMust(t, err)
		state, _ := a.store.Tip()
		_, err = a.FinalizeBlock(t.Context(), appRequest(a, ledgerBlock(state, state.at)))
		appMust(t, err)
		abort := errors.New("rollback split policy check")
		err = a.store.db.Update(func(tx *bolt.Tx) error {
			if err := a.pending.next.writePrepared(tx); err != nil {
				return err
			}
			j, err := journalFor(tx)
			if err != nil {
				return err
			}
			if mode == createHeightJournal {
				child := j.Bucket.Bucket(heightKey(1))
				if j.FillPercent != 1 || child == nil || child.FillPercent != bolt.DefaultFillPercent {
					return errors.New("expected only the directory to use dense splits")
				}
			} else if j.FillPercent != bolt.DefaultFillPercent {
				return errors.New("changed flat journal fill")
			}
			return abort
		})
		if !errors.Is(err, abort) {
			t.Fatal(err)
		}
		_, err = a.Commit(t.Context(), nil)
		appMust(t, err)
		appMust(t, a.Close())
		a = testApplication(t, path)
		check(a)
		appMust(t, a.store.Audit())
		appMust(t, a.Close())
	}
}

func TestPackedDecisionSplits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	appMust(t, packedFixture(t, path, true).Close())
	a := testApplication(t, path)
	_, init := appProfile(t)
	_, err := a.InitChain(t.Context(), init)
	appMust(t, err)
	// About two and a half pages of ordered entries. Each positive
	// height has a 16-byte leaf element, 8-byte key and 64-byte value.
	count := 5 * a.store.db.Info().PageSize / (2 * (16 + 8 + 64))
	for i := range count {
		state, _ := a.store.Tip()
		at := init.Time.Add(time.Duration(i) * time.Second)
		_, err := a.FinalizeBlock(t.Context(), appRequest(a, ledgerBlock(state, at)))
		appMust(t, err)
		_, err = a.Commit(t.Context(), nil)
		appMust(t, err)
	}
	appMust(t, a.Close())
	a = testApplication(t, path)
	appMust(t, a.store.db.View(func(tx *bolt.Tx) error {
		idx := tx.Bucket(decisions)
		stats := idx.Stats()
		if stats.KeyN != count+1 || stats.LeafPageN != 3 || idx.FillPercent != bolt.DefaultFillPercent {
			return errors.New("unexpected decision pages or persisted split policy")
		}
		return nil
	}))
	appMust(t, a.store.Audit())
}
