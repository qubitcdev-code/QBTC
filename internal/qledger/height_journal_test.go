package qledger

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func heightFixture(t *testing.T, path string) *Store {
	t.Helper()
	s, err := CreateHeightJournal(path, ledgerManifest(t))
	appMust(t, err)
	t.Cleanup(func() { s.Close() })
	checkResidentLayout(t, s, true)
	if !s.HeightJournal() || !s.PackedJournal() {
		t.Fatal("expected packed per-height storage")
	}
	return s
}

func TestHeightJournalEquivalence(t *testing.T) {
	f := makeWallet(t)
	dir := t.TempDir()
	flat := packedApplication(t, filepath.Join(dir, "flat"), f, createPackedResident)
	path := filepath.Join(dir, "height")
	split := packedApplication(t, path, f, createHeightJournal)
	matchApplications(t, flat, split)
	applyBoth(t, flat, split, f.successor)
	backup := filepath.Join(dir, "backup")
	// Inspect the actual keys without either layout's decoding helper.
	appMust(t, flat.store.db.View(func(left *bolt.Tx) error {
		return split.store.db.View(func(right *bolt.Tx) error {
			v2, v3 := left.Bucket(packedJournal), right.Bucket([]byte("QNR2/journal/3"))
			if v3 == nil || right.Bucket(journal) != nil || right.Bucket(packedJournal) != nil {
				t.Fatal("wrong journal marker")
			}
			for h := int64(0); h <= f.successor.Height; h++ {
				key := heightKey(h)
				if !bytes.Equal(left.Bucket(decisions).Get(key), right.Bucket(decisions).Get(key)) {
					t.Fatal("different ABCI identity", h)
				}
				want := v2.Get(key)
				if h == 0 {
					if len(want) != 96 || !bytes.Equal(v3.Get(key), want) {
						t.Fatal("changed genesis")
					}
					continue
				}
				child := v3.Bucket(key)
				if child == nil {
					t.Fatal("expected height bucket", h)
				}
				cursor := child.Cursor()
				k, v := cursor.First()
				if string(k) != "row" || len(v) == 0 || !bytes.Equal(v, want) {
					t.Fatal("different packed envelope", h)
				}
				if extra, _ := cursor.Next(); extra != nil {
					t.Fatal("unexpected second entry", h)
				}
				if (h == 2 && v[0] != rowS2) || (h != 2 && v[0] != rowLiteral) {
					t.Fatal("unexpected codec", h)
				}
			}
			// CopyFile reuses the store's existing-file-only opener.
			// Supply a separate, newly created backup destination.
			out, err := os.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			_, err = right.WriteTo(out)
			return errors.Join(err, out.Close())
		})
	}))
	appMust(t, split.Close())
	if _, err := CreateHeightJournal(path, ledgerManifest(t)); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote a height journal", err)
	}
	want, root := flat.store.Tip()
	for _, file := range []string{path, backup} {
		s, err := OpenReplica(file, ledgerManifest(t), utxo.Hash{})
		appMust(t, err)
		checkResidentLayout(t, s, true)
		got, hash := s.Tip()
		if !s.HeightJournal() || !s.PackedJournal() || root != hash || !bytes.Equal(s.tip.encoded, flat.store.tip.encoded) ||
			got.Counters().Fees != want.Counters().Fees || got.Counters().Fees == ([4]utxo.Amount{}) || got.Totals() != want.Totals() {
			t.Fatal("tip or fees changed after reopen")
		}
		for h := int64(0); h <= f.successor.Height; h++ {
			expected, digest, err := flat.store.JournalCheckpoint(h)
			appMust(t, err)
			actual, chain, err := s.JournalCheckpoint(h)
			appMust(t, err)
			if actual != expected || chain != digest {
				t.Fatal("different historical commitment", h)
			}
		}
		appMust(t, s.Audit())
		appMust(t, s.Close())
	}
}

func TestHeightJournalRequiresFreshResident(t *testing.T) {
	m := ledgerManifest(t)
	path := filepath.Join(t.TempDir(), "ledger")
	s := packedFixture(t, path, false)
	appMust(t, s.Close())
	if _, err := CreateHeightJournal(path, m); !errors.Is(err, os.ErrExist) {
		t.Fatal("changed an existing packed store", err)
	}
	s = openFixture(t, path)
	if s.HeightJournal() || s.ResidentIndex() || !s.PackedJournal() {
		t.Fatal("changed an existing layout")
	}
	// Even a valid genesis alone cannot select this layout on a disk tree.
	appMust(t, s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(packedJournal); err != nil {
			return err
		}
		b, err := tx.CreateBucket(heightJournal)
		if err != nil {
			return err
		}
		return b.Put(heightKey(0), s.tip.row)
	}))
	rejectJournalCheckpoint(t, s, 0, errStore)
	appMust(t, s.Close())
	if db, err := Open(path, m); !errors.Is(err, errStore) {
		if db != nil {
			db.Close()
		}
		t.Fatal("accepted a disk-backed height journal", err)
	}
}

func TestHeightJournalCorruption(t *testing.T) {
	for _, kind := range []string{
		"missing", "missing predecessor", "direct", "empty", "wrong key", "nested row", "extra value", "extra bucket",
		"checksum", "other block", "genesis bucket", "plain", "flat packed", "unknown", "snapshot",
	} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger")
			s := heightFixture(t, path)
			state, _ := s.Tip()
			state = applyLedger(t, s, ledgerBlock(state, state.at))
			state = applyLedger(t, s, ledgerBlock(state, state.at.Add(time.Second)))
			if kind == "missing predecessor" {
				applyLedger(t, s, ledgerBlock(state, state.at.Add(time.Second)))
			}
			h := int64(1)
			appMust(t, s.db.Update(func(tx *bolt.Tx) error {
				b := tx.Bucket(heightJournal)
				key := heightKey(h)
				child := b.Bucket(key)
				raw := bytes.Clone(child.Get(heightRow))
				switch kind {
				case "missing":
					return b.DeleteBucket(key)
				case "missing predecessor":
					// Keep both the requested row at two and the pinned
					// tip at three intact. Remove only the previous row.
					h = 2
					return b.DeleteBucket(key)
				case "direct":
					appMust(t, b.DeleteBucket(key))
					return b.Put(key, raw)
				case "empty":
					return child.Delete(heightRow)
				case "wrong key":
					appMust(t, child.Delete(heightRow))
					return child.Put([]byte("other"), raw)
				case "nested row":
					appMust(t, child.Delete(heightRow))
					_, err := child.CreateBucket(heightRow)
					return err
				case "extra value":
					return child.Put([]byte("z"), raw)
				case "extra bucket":
					_, err := child.CreateBucket([]byte("z"))
					return err
				case "checksum":
					raw[len(raw)-1] ^= 1
					return child.Put(heightRow, raw)
				case "other block":
					return child.Put(heightRow, s.tip.encoded)
				case "genesis bucket":
					h = 0
					appMust(t, b.Delete(heightKey(0)))
					_, err := b.CreateBucket(heightKey(0))
					return err
				default:
					markers := map[string][]byte{"plain": journal, "flat packed": packedJournal, "unknown": []byte("QNR2/journal/4"), "snapshot": snapshotBucket}
					_, err := tx.CreateBucket(markers[kind])
					return err
				}
			}))
			rejectJournalCheckpoint(t, s, h, errStore)
			if root, err := s.HistoricalRoot(h); !errors.Is(err, errStore) || root != (utxo.Hash{}) {
				t.Fatal("returned a root from an invalid history slot", err)
			}
			if s.Audit() == nil {
				t.Fatal("audited a corrupt journal")
			}
			appMust(t, s.Close())
			if db, err := Open(path, ledgerManifest(t)); err == nil {
				db.Close()
				t.Fatal("reopened a corrupt journal")
			}
		})
	}
}

// Isolate one synchronous journal append, excluding execution, compression,
// the decision index and tree updates. Reuse the same full block envelope
// at successive keys in disposable databases. Use a fixed count such as
// -benchtime=64x for equal histories and bounded disk usage.
func BenchmarkHeightJournalAppend(b *testing.B) {
	block := fullJournalBlock(b)
	row, err := encodeBlockRow(block)
	if err != nil {
		b.Fatal(err)
	}
	sealRecord(row, utxo.Hash{1}, utxo.Hash{2}, block.Height)
	packed, err := packRow(row)
	if err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"flat", "height"} {
		b.Run(name, func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "journal.db")
			var s *Store
			var err error
			if name == "height" {
				s, err = CreateHeightJournal(path, ledgerManifest(b))
			} else {
				s, err = CreatePacked(path, ledgerManifest(b), true)
			}
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			db := s.db
			if db.NoSync || db.NoGrowSync || db.NoFreelistSync {
				b.Fatal("unexpected synchronization settings")
			}
			var h int64
			appendOne := func(tx *bolt.Tx) error {
				j, err := journalFor(tx)
				if err != nil {
					return err
				}
				h++
				return j.appendRow(h, packed)
			}
			// Start after the first flat leaf splits.
			for range 8 {
				if err := db.Update(appendOne); err != nil {
					b.Fatal(err)
				}
			}
			space := func() (live, highWater int64) {
				if err := db.View(func(tx *bolt.Tx) error {
					j, err := journalFor(tx)
					if err != nil {
						return err
					}
					stats := j.Stats()
					live = int64(stats.BranchAlloc + stats.LeafAlloc)
					highWater = tx.Size()
					return nil
				}); err != nil {
					b.Fatal(err)
				}
				return live, highWater
			}
			live0, size0 := space()
			before := db.Stats().TxStats
			b.ReportAllocs()
			b.SetBytes(int64(len(packed)))
			for b.Loop() {
				if err := db.Update(appendOne); err != nil {
					b.Fatal(err)
				}
			}
			after := db.Stats().TxStats
			live, size := space()
			n := float64(b.N)
			b.ReportMetric(float64(len(packed)), "packed-B/op")
			b.ReportMetric(float64(after.GetPageAlloc()-before.GetPageAlloc())/n, "page-B/op")
			b.ReportMetric(float64(after.GetWrite()-before.GetWrite())/n, "writes/op")
			b.ReportMetric(float64(live-live0)/n, "journal-B/op")
			b.ReportMetric(float64(size-size0)/n, "high-water-B/op")
		})
	}
}
