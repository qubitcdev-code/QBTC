package qtree

import (
	"errors"
	"maps"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// The resident map can inform allocation. It cannot describe which
// records to audit or replace the final node and root comparisons.
func TestResidentAuditIndependentCounts(t *testing.T) {
	db := layoutDatabase(t, filepath.Join(t.TempDir(), "store"), 4096, false)
	r := residentDatabase(t, db)
	check := func(tx *bolt.Tx, index *Resident, valid bool) {
		t.Helper()
		root, err := index.Audit(tx)
		if valid {
			if err != nil || root != r.root {
				t.Fatalf("audit got %x, %v", root, err)
			}
		} else if !errors.Is(err, corrupt) {
			t.Fatalf("audit accepted inconsistent state: %x, %v", root, err)
		}
	}
	original := func() {
		t.Helper()
		if err := db.View(func(tx *bolt.Tx) error { check(tx, r, true); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	original()
	applyIndex(t, db, r, map[string][]byte{"first": {1}})
	original()
	applyIndex(t, db, r, map[string][]byte{"second": {2}, "third": {3}, "fourth": {4}})
	original()
	stop := errors.New("abort changes")
	if err := db.View(func(tx *bolt.Tx) error {
		clone := func() *Resident {
			return &Resident{db: r.db, root: r.root, index: maps.Clone(r.index), version: r.version}
		}
		short := clone()
		for id, n := range short.index {
			if n.depth == 256 {
				delete(short.index, id)
			}
		}
		check(tx, short, false)
		extra := clone()
		var orphan digest
		if _, ok := extra.index[orphan]; ok {
			t.Fatal("fixture needs a new ID")
		}
		extra.index[orphan] = extra.index[r.root]
		check(tx, extra, false)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*bolt.Bucket) error{
		func(b *bolt.Bucket) error { return b.Delete([]byte("first")) },
		func(b *bolt.Bucket) error { return b.Put([]byte("fifth"), []byte{5}) },
		func(b *bolt.Bucket) error { return b.Put([]byte("first"), []byte{7}) },
	} {
		if err := db.Update(func(tx *bolt.Tx) error {
			if err := edit(tx.Bucket(records)); err != nil {
				return err
			}
			check(tx, r, false)
			return stop
		}); !errors.Is(err, stop) {
			t.Fatal(err)
		}
		original()
	}
}
