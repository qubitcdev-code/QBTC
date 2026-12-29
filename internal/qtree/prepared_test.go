package qtree

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func prepareEdits(t *testing.T, db *bolt.DB, r *Resident, changes map[string][]byte, keep bool) *Prepared {
	t.Helper()
	var p *Prepared
	err := db.View(func(tx *bolt.Tx) error {
		want, err := r.Preview(tx, changes)
		if err != nil {
			return err
		}
		var got digest
		got, p, err = r.Prepare(tx, changes)
		if err != nil || got != want || (p != nil) != keep {
			return fmt.Errorf("unexpected preview %x, plan present %t: %v", got, p != nil, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPreparedResidentPublication(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "db"))
	r := seedResident(t, db)
	old, saved := r.root, maps.Clone(r.index)
	edits := map[string][]byte{"a": nil, "b": {}, "c": {7}}
	p := prepareEdits(t, db, r, edits, true)
	err := db.Update(func(tx *bolt.Tx) error {
		if !p.matches(r, tx, edits) {
			return errors.New("expected a reusable preview")
		}
		root, err := r.ApplyPrepared(tx, edits, p)
		if err != nil || root != p.root || r.root != old || !maps.Equal(r.index, saved) {
			return fmt.Errorf("incorrect publication before commit: %v", err)
		}
		edits["c"][0]++
		if _, err := r.ApplyPrepared(tx, edits, p); !errors.Is(err, corrupt) {
			return errors.New("second update accepted")
		}
		if _, err := r.Root(tx); !errors.Is(err, corrupt) {
			return errors.New("read staged values")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	layoutProofs(t, db, r, p.root, []string{"a", "b", "c"}, map[string][]byte{"b": {}, "c": {7}})
}

func TestPreparedAuthenticatesInputs(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "db"))
	r := seedResident(t, db)
	// Removing a promotes b. The surviving leaf is read but never retired.
	edits := map[string][]byte{"a": nil}
	p := prepareEdits(t, db, r, edits, true)
	before, saved := r.root, maps.Clone(r.index)
	for id, n := range saved {
		for _, remove := range []bool{false, true} {
			if remove {
				delete(r.index, id)
			} else {
				bad := n
				bad.child[1][0] ^= 1
				r.index[id] = bad
			}
			err := db.Update(func(tx *bolt.Tx) error {
				_, err := r.ApplyPrepared(tx, edits, p)
				return err
			})
			r.index[id] = n
			if !errors.Is(err, corrupt) {
				t.Fatalf("accepted altered resident node %x, removed %t: %v", id, remove, err)
			}
		}
	}
	edits["z"] = []byte{7}
	p = prepareEdits(t, db, r, edits, true)
	for _, kind := range []string{"missing", "changed", "empty", "bucket"} {
		err := db.Update(func(tx *bolt.Tx) error {
			d := tx.Bucket(records)
			var err error
			switch kind {
			case "missing":
				err = d.Delete([]byte("a"))
			case "changed":
				err = d.Put([]byte("a"), []byte{2})
			case "empty":
				err = d.Put([]byte("z"), []byte{})
			case "bucket":
				_, err = d.CreateBucket([]byte("z"))
			}
			if err != nil {
				return err
			}
			_, err = r.ApplyPrepared(tx, edits, p)
			// Inspect the writer before rollback. Ordinary Apply stages
			// the sorted prefix and stops at the first broken record.
			if kind == "empty" || kind == "bucket" {
				z := []byte("z")
				if d.Get([]byte("a")) != nil ||
					(kind == "empty" && (d.Get(z) == nil || len(d.Get(z)) != 0)) ||
					(kind == "bucket" && d.Bucket(z) == nil) {
					return errors.New("wrong prefix at the second record")
				}
			} else if d.Get([]byte("z")) != nil {
				return errors.New("write continued past the first error")
			}
			return err
		})
		if !errors.Is(err, corrupt) || r.root != before || !maps.Equal(r.index, saved) {
			t.Fatalf("accepted %s record or leaked changes: %v", kind, err)
		}
	}
}

func TestPreparedFallback(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "db"))
	r := seedResident(t, db)
	other := loadIndex(t, db)
	changes := map[string][]byte{"a": {3}, "x": nil}
	p := prepareEdits(t, db, r, changes, true)
	abort := errors.New("rollback")
	try := func(index *Resident, edits map[string][]byte) {
		t.Helper()
		err := db.Update(func(tx *bolt.Tx) error {
			if p.matches(index, tx, edits) {
				return errors.New("unexpected plan match")
			}
			want, err := index.Preview(tx, edits)
			if err != nil {
				return err
			}
			got, err := index.ApplyPrepared(tx, edits, p)
			if err != nil || got != want {
				return fmt.Errorf("stale preview used: %v", err)
			}
			return abort
		})
		if !errors.Is(err, abort) {
			t.Fatal(err)
		}
	}
	try(other, changes)
	try(r, map[string][]byte{"a": {3}, "x": {}})
	try(r, map[string][]byte{"a": {3}, "y": nil})
	try(r, map[string][]byte{"a": {3}})
	changes["a"][0]++
	try(r, changes)
	changes["a"][0]--
	// An unrelated committed write advances the snapshot without
	// changing either the root or the index version.
	if err := db.Update(func(*bolt.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	try(r, changes)
	applyIndex(t, db, r, map[string][]byte{"b": {8}})
	try(r, changes)
	if err := db.View(func(tx *bolt.Tx) error {
		_, err := r.ApplyPrepared(tx, changes, p)
		return err
	}); !errors.Is(err, bolt.ErrTxNotWritable) {
		t.Fatal("read-only transaction", err)
	}
}

func TestPreparedAcrossLeaves(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db := layoutDatabase(t, path, 4096, false)
	r := residentDatabase(t, db)
	seed, edits := map[string][]byte{}, map[string][]byte{}
	key := func(i int) string { return fmt.Sprintf("%04d", i) }
	for i := 0; i < 512; i += 2 {
		seed[key(i)] = bytes.Repeat([]byte{byte(i)}, 64)
		if i%8 == 0 {
			edits[key(i)], edits[key(i+1)] = nil, []byte{}
		}
	}
	seed[key(510)], edits[key(510)], edits[key(512)] = []byte{}, []byte{1}, []byte{2}
	applyIndex(t, db, r, seed)
	p := prepareEdits(t, db, r, edits, true)
	if err := db.Update(func(tx *bolt.Tx) error {
		if tx.Bucket(records).Stats().LeafPageN < 2 || !p.matches(r, tx, edits) {
			return errors.New("expected a matching multi-page batch")
		}
		_, err := r.ApplyPrepared(tx, edits, p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(t, path)
	reloaded := loadIndex(t, db)
	if reloaded == nil || reloaded.root != p.root || !maps.Equal(reloaded.index, r.index) {
		t.Fatal("changed multi-page tree on reopen")
	}
}

func TestPreparedLimits(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "db"))
	r := residentDatabase(t, db)
	edits := make(map[string][]byte)
	for i := range maxPreparedEdits {
		edits[fmt.Sprint(i)] = []byte{1}
	}
	prepareEdits(t, db, r, edits, true)
	edits["extra"] = nil
	prepareEdits(t, db, r, edits, false)
	big := bytes.Repeat([]byte{1}, maxPreparedBytes)
	prepareEdits(t, db, r, map[string][]byte{"a": big[1:]}, true)
	prepareEdits(t, db, r, map[string][]byte{"a": big}, false)
	applyIndex(t, db, r, map[string][]byte{"a": big})
	prepareEdits(t, db, r, map[string][]byte{"a": nil}, false)
	p := &Prepared{owner: r, reads: make([]observedNode, maxPreparedReads)}
	p.observe(r.root, r.index[r.root])
	if p.owner != nil || len(p.reads) != maxPreparedReads {
		t.Fatal("unbounded read set")
	}
	disk := open(t, filepath.Join(t.TempDir(), "disk"))
	prepareEdits(t, disk, nil, map[string][]byte{"b": {}}, false)
	if err := db.Update(func(tx *bolt.Tx) error {
		_, plan, err := r.Prepare(tx, nil)
		if err != nil || plan != nil {
			return fmt.Errorf("retained a writer preview: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedReadLimitCommit(t *testing.T) {
	db := layoutDatabase(t, filepath.Join(t.TempDir(), "tree"), 4096, false)
	r := residentDatabase(t, db)
	before := seedLayout(t, db, r, 65536)
	// Walk absent coins without staging any ancestors. This exceeds
	// the read limit before the final insertion changes the root.
	edits := map[string][]byte{"z": {1}}
	for i := range maxPreparedEdits - 1 {
		edits[layoutKey('C', i)] = nil
	}
	p := prepareEdits(t, db, r, edits, false)
	if err := db.Update(func(tx *bolt.Tx) error {
		want, err := r.Preview(tx, edits)
		if err != nil || want == before {
			return errors.New("expected a changed root")
		}
		got, err := r.ApplyPrepared(tx, edits, p)
		if err != nil || got != want {
			return fmt.Errorf("failed to apply oversized preview: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rebuilt := loadIndex(t, db); rebuilt == nil || rebuilt.root != r.root || !maps.Equal(rebuilt.index, r.index) {
		t.Fatal("inconsistent fallback commit")
	}
}

// Use a fixed iteration count for identical edits in both arms. The
// writer time includes DB.Update and the original synchronization calls.
func BenchmarkResidentCommit(b *testing.B) {
	for _, ids := range []int{layoutLanes, 198000} {
		for _, mode := range []string{"repeat", "prepared"} {
			b.Run(fmt.Sprintf("ids=%d/%s", ids, mode), func(b *testing.B) {
				db := layoutDatabase(b, filepath.Join(b.TempDir(), "tree"), 4096, false)
				r := residentDatabase(b, db)
				seedLayout(b, db, r, ids)
				before := db.Stats().TxStats
				var writer time.Duration
				next := ids
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					changes := layoutCoins(next, layoutBatch, true)
					next += layoutBatch
					b.StartTimer()
					var want digest
					var p *Prepared
					err := db.View(func(tx *bolt.Tx) error {
						var err error
						if mode == "prepared" {
							want, p, err = r.Prepare(tx, changes)
						} else {
							want, err = r.Preview(tx, changes)
						}
						return err
					})
					if err != nil || (mode == "prepared") != (p != nil) {
						b.Fatal("unexpected preview", err)
					}
					start := time.Now()
					err = db.Update(func(tx *bolt.Tx) error {
						_, err := r.ApplyPrepared(tx, changes, p)
						return err
					})
					writer += time.Since(start)
					if err != nil || r.root != want {
						b.Fatal("unexpected commit", err)
					}
				}
				after := db.Stats().TxStats
				b.ReportMetric(float64(writer)/float64(b.N), "writer-ns/op")
				b.ReportMetric(float64(after.GetPageAlloc()-before.GetPageAlloc())/float64(b.N), "page-B/op")
				loadIndex(b, db)
			})
		}
	}
}
