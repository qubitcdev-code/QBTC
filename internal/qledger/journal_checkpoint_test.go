package qledger

import (
	"bytes"
	"errors"
	"maps"
	"path/filepath"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func rejectJournalCheckpoint(t *testing.T, s *Store, height int64, want error) {
	t.Helper()
	root, chain, err := s.JournalCheckpoint(height)
	if !errors.Is(err, want) || root != (utxo.Hash{}) || chain != (utxo.Hash{}) {
		t.Fatalf("height %d: expected empty checkpoint and %v, got %x %x %v", height, want, root, chain, err)
	}
}

func TestJournalCheckpoint(t *testing.T) {
	// Sign two independent transfers once. Both orders spend the exact
	// same grants and produce the same outputs and fees.
	m := ledgerManifest(t)
	grants := bytes.Repeat(m[headerSize:headerSize+grantSize], 2)
	m = append(le.AppendUint32(m[:headerSize-4], 2), grants...)
	ref, err := Open(filepath.Join(t.TempDir(), "reference.db"), m)
	appMust(t, err)
	defer ref.Close()
	s, _ := ref.Tip()
	txs := make([][]byte, 2)
	for i := range txs {
		point := utxo.Outpoint{TxID: digest("grant", s.network[:], le.AppendUint32(nil, uint32(i)))}
		coin, err := ref.Lookup(point)
		appMust(t, err)
		txs[i], _ = signLedger(t, s, point, coin, uint64(8+i))
	}
	first := ledgerBlock(s, s.at, txs...)
	want := []checkpoint{ref.tip}
	s = applyLedger(t, ref, first)
	want = append(want, ref.tip)
	second := ledgerBlock(s, s.at.Add(time.Second))
	applyLedger(t, ref, second)
	want = append(want, ref.tip)
	balances, err := ref.Balances()
	appMust(t, err)

	for _, tc := range []struct {
		name                      string
		resident, packed, reverse bool
	}{
		{"disk", false, false, false},
		{"resident", true, false, false},
		{"packed", false, true, false},
		{"resident-packed", true, true, false},
		{"reversed", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger.db")
			var db *Store
			var err error
			switch {
			case tc.packed:
				db, err = CreatePacked(path, m, tc.resident)
			case tc.resident:
				db, err = CreateResident(path, m)
			default:
				db, err = Open(path, m)
			}
			appMust(t, err)
			defer db.Close()
			b := first
			if tc.reverse {
				// The host supplies the block hash. Keep it fixed to isolate
				// the effect of execution order on the local journal.
				b.Transactions = [][]byte{txs[1], txs[0]}
			}
			applyLedger(t, db, b)
			if tc.packed && (len(db.tip.encoded) == 0 || db.tip.encoded[0] != rowS2) {
				t.Fatal("expected compressed transfers")
			}
			applyLedger(t, db, second)
			appMust(t, db.Close())
			reopened, err := Open(path, m)
			appMust(t, err)
			defer reopened.Close()
			got, err := reopened.Balances()
			appMust(t, err)
			if !maps.Equal(got, balances) {
				t.Fatal("transfer order changed balances")
			}
			for h, expected := range want {
				root, chain, err := reopened.JournalCheckpoint(int64(h))
				appMust(t, err)
				historical, err := reopened.HistoricalRoot(int64(h))
				appMust(t, err)
				if root != expected.root || root != historical {
					t.Fatalf("wrong root at height %d", h)
				}
				// Reversal changes both the historical row and the digest
				// carried forward by the identical empty successor.
				same := h == 0 || !tc.reverse
				if chain == (utxo.Hash{}) || (chain == expected.chain) != same {
					t.Fatalf("wrong execution digest at height %d", h)
				}
			}
			rejectJournalCheckpoint(t, reopened, -1, utxo.ErrHeight)
			rejectJournalCheckpoint(t, reopened, 3, utxo.ErrHeight)
		})
	}
}

func TestJournalCheckpointRejectsSnapshot(t *testing.T) {
	f, file, pin := snapshotFixture(t)
	path := filepath.Join(t.TempDir(), "restored.db")
	raw, _ := appProfile(t)
	appMust(t, RestoreSnapshot(path, raw, file, pin))
	a := openRestored(t, path, pin)
	applyBoth(t, f.app, a, f.successor)
	for _, h := range []int64{0, f.current.Height, f.successor.Height} {
		want, err := f.app.Store().HistoricalRoot(h)
		appMust(t, err)
		got, err := a.Store().HistoricalRoot(h)
		appMust(t, err)
		if got != want {
			t.Fatalf("wrong restored root at height %d", h)
		}
		rejectJournalCheckpoint(t, a.Store(), h, errSnapshot)
	}
	if _, err := a.Store().HistoricalRoot(1); !errors.Is(err, utxo.ErrHeight) {
		t.Fatal("accepted a height below the restored base", err)
	}
}

func TestJournalCheckpointReadFailure(t *testing.T) {
	db := packedFixture(t, filepath.Join(t.TempDir(), "ledger.db"), false)
	b := prepareCut(t, db)
	applyLedger(t, db, b)
	appMust(t, db.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(packedJournal).Delete(heightKey(b.Height - 1))
	}))
	rejectJournalCheckpoint(t, db, b.Height-1, errStore)
	appMust(t, db.Close())
	rejectJournalCheckpoint(t, db, b.Height, bolt.ErrDatabaseNotOpen)
}
