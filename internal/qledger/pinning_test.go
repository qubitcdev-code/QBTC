package qledger

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
)

func TestPinOwnsLatestJournalRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	db := openFixture(t, path)
	b := prepareCut(t, db)
	if _, err := db.Apply(b); err != nil {
		t.Fatal(err)
	}
	// Neither the caller nor a subsequent transaction may change the pin.
	b.Transactions[0][0] ^= 1
	for pass := 0; pass < 2; pass++ {
		if pass == 1 {
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db = openFixture(t, path)
		}
		if err := db.Audit(); err != nil {
			t.Fatal(err)
		}
		for _, offset := range []int{0, 32, 64, len(db.tip.row) - 1} {
			tx, err := db.db.Begin(true)
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer tx.Rollback()
				if err := db.pinned(tx); err != nil {
					t.Fatal(err)
				}
				k := heightKey(b.Height)
				raw := bytes.Clone(tx.Bucket(journal).Get(k))
				raw[offset] ^= 1
				if err := tx.Bucket(journal).Put(k, raw); err != nil {
					t.Fatal(err)
				}
				if err := db.pinned(tx); !errors.Is(err, errStore) {
					t.Fatalf("pass %d accepted a changed row at offset %d", pass, offset)
				}
			}()
		}
	}
}

// Measure the row comparison only, excluding database lookup and the
// other state checks. Use separate backing storage as on a mapped read.
func BenchmarkPin(b *testing.B) {
	row := bytes.Repeat([]byte{0x53}, 690<<10)
	raw := bytes.Clone(row)
	want := digest("row", row)
	b.Run("hash", func(b *testing.B) {
		b.SetBytes(int64(len(raw)))
		for b.Loop() {
			if digest("row", raw) != want {
				b.Fatal("mismatch")
			}
		}
	})
	b.Run("exact", func(b *testing.B) {
		b.SetBytes(int64(len(raw)))
		for b.Loop() {
			if !bytes.Equal(raw, row) {
				b.Fatal("mismatch")
			}
		}
	})
}
