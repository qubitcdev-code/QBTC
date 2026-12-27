package qindex

import (
	"testing"

	dbm "github.com/cometbft/cometbft-db"
)

func TestBatchParity(t *testing.T) {
	checkProviders(t, func(t *testing.T, d dbm.DB) {
		key, keep := []byte("replace"), []byte("keep")
		for _, mode := range []string{"discard", "write", "sync"} {
			indexOK(t, d.Set(key, key))
			indexOK(t, d.Delete(keep))
			b := d.NewBatch()
			if b.Set(nil, key) == nil || b.Set(key, nil) == nil || b.Delete([]byte{}) == nil {
				t.Fatal("batch accepted an empty key or nil value")
			}
			indexOK(t, b.Delete(key))
			indexOK(t, b.Set(keep, key))
			indexOK(t, b.Set(keep, []byte{}))
			checkEntry(t, d, key, key)
			checkEntry(t, d, keep, nil)
			switch mode {
			case "discard":
				indexOK(t, b.Close())
				checkEntry(t, d, key, key)
				checkEntry(t, d, keep, nil)
			case "write":
				indexOK(t, b.Write())
			case "sync":
				indexOK(t, b.WriteSync())
			}
			if mode != "discard" {
				checkEntry(t, d, key, nil)
				checkEntry(t, d, keep, []byte{})
			}
			if b.Write() == nil || b.WriteSync() == nil || b.Delete(key) == nil || b.Set(key, key) == nil {
				t.Fatalf("reused %s batch", mode)
			}
			indexOK(t, b.Close())
			indexOK(t, b.Close())
		}
		empty := d.NewBatch()
		indexOK(t, empty.WriteSync())
		indexOK(t, empty.Close())
	})
}
