package qindex

import (
	"testing"

	dbm "github.com/cometbft/cometbft-db"
)

func TestDatabaseConcurrentAccess(t *testing.T) {
	checkProviders(t, func(t *testing.T, d dbm.DB) {
		keys := []string{"a", "ab", "az"}
		for _, k := range keys {
			indexOK(t, d.Set([]byte(k), []byte(k)))
		}
		indexOK(t, d.Compact(nil, nil))
		start, end := []byte("a"), []byte("b")
		for n := range byte(8) {
			// Hold the cursor across a sync batch outside its domain.
			it, err := d.Iterator(start, end)
			indexOK(t, err)
			b := d.NewBatch()
			indexOK(t, b.Set(end, []byte{n}))
			indexOK(t, b.Set([]byte("latest"), []byte{n}))
			done := make(chan error, 1)
			go func() { done <- b.WriteSync() }()
			for _, k := range keys {
				if got, err := d.Get([]byte(k)); err != nil || string(got) != k {
					t.Errorf("overlapping read of %q: %q, %v", k, got, err)
				}
			}
			err = <-done
			checkRange(t, it, start, end, keys)
			indexOK(t, b.Close())
			indexOK(t, err)
			checkEntry(t, d, end, []byte{n})
			checkEntry(t, d, []byte("latest"), []byte{n})
		}
	})
}
