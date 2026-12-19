package qtree

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func seedResident(t *testing.T, db *bolt.DB) *Resident {
	t.Helper()
	var r *Resident
	var want digest
	changes := map[string][]byte{"a": {1}, "b": {2}}
	err := db.Update(func(tx *bolt.Tx) error {
		var err error
		r, err = InitResident(tx)
		if err != nil {
			return err
		}
		want, err = r.Preview(tx, changes)
		if err != nil {
			return err
		}
		got, err := r.Apply(tx, changes)
		if err != nil || got != want || r.root != empty || len(r.index) != 0 ||
			!bytes.Equal(tx.Bucket(meta).Get(rootKey), want[:]) {
			return fmt.Errorf("incorrect pre-commit state: %v", err)
		}
		changes["a"][0] = 9
		return nil
	})
	if err != nil || r.root != want || len(r.index) != 3 {
		t.Fatalf("seed publication: %v", err)
	}
	return r
}

func TestResidentSelection(t *testing.T) {
	for _, byPath := range []bool{false, true} {
		db := layoutDatabase(t, filepath.Join(t.TempDir(), "disk"), 4096, byPath)
		apply(t, db, map[string][]byte{"a": {1}}, true)
		if loadIndex(t, db) != nil {
			t.Fatal("unexpected resident handle for a disk index")
		}
		if err := db.Update(func(tx *bolt.Tx) error {
			_, err := InitResident(tx)
			return err
		}); !errors.Is(err, corrupt) {
			t.Fatal("changed disk profile")
		}
	}

	db := open(t, filepath.Join(t.TempDir(), "resident"))
	if err := db.View(func(tx *bolt.Tx) error {
		_, err := LoadResident(tx)
		return err
	}); !errors.Is(err, corrupt) {
		t.Fatal("loaded an uninitialized database")
	}
	r := seedResident(t, db)
	err := db.Update(func(tx *bolt.Tx) error {
		data, m := tx.Bucket(records), tx.Bucket(meta)
		if tx.Bucket(nodes) != nil || tx.Bucket(paths) != nil || data == nil || m == nil ||
			string(m.Get(layoutMarker)) != "resident/1" || !bytes.Equal(m.Get(rootKey), r.root[:]) ||
			m.Stats().KeyN != 2 || data.Stats().KeyN != 2 || !bytes.Equal(data.Get([]byte("a")), []byte{1}) {
			return errors.New("unexpected durable layout")
		}
		k := []byte("a")
		_, root := Root(tx)
		_, get := Get(tx, k)
		_, preview := Preview(tx, nil)
		_, apply := Apply(tx, nil)
		_, _, proof := Prove(tx, k)
		_, audit := Audit(tx)
		walk := Walk(tx, func(_, _ []byte) error { return nil })
		_, init := InitResident(tx)
		_, load := LoadResident(tx)
		for i, e := range []error{root, get, preview, apply, proof, audit, walk, init, load, InitPaths(tx)} {
			if !errors.Is(e, corrupt) {
				return fmt.Errorf("wrong layout accepted by operation %d: %v", i, e)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestResidentPublication(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "publication"))
	abort := errors.New("rollback")
	var abandoned *Resident
	err := db.Update(func(tx *bolt.Tx) error {
		var err error
		abandoned, err = InitResident(tx)
		if err != nil {
			return err
		}
		if _, err := abandoned.Apply(tx, nil); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	r := residentDatabase(t, db)
	if err := db.View(func(tx *bolt.Tx) error {
		_, err := abandoned.Root(tx)
		return err
	}); !errors.Is(err, corrupt) {
		t.Fatal("reused a rolled-back initializer")
	}
	applyIndex(t, db, r, map[string][]byte{"a": {1}})
	old, saved := r.root, maps.Clone(r.index)
	for _, edits := range []map[string][]byte{nil, {"a": {1}}, {"a": nil, "b": {2}}} {
		err := db.Update(func(tx *bolt.Tx) error {
			if _, err := r.Apply(tx, edits); err != nil {
				return err
			}
			if _, err := r.Apply(tx, nil); !errors.Is(err, corrupt) {
				return errors.New("second update accepted in one transaction")
			}
			if _, err := r.Root(tx); !errors.Is(err, corrupt) {
				return errors.New("staged root used for a read")
			}
			if !maps.Equal(r.index, saved) || r.root != old {
				return errors.New("published before commit")
			}
			return abort
		})
		if !errors.Is(err, abort) || !maps.Equal(r.index, saved) || r.root != old {
			t.Fatalf("rollback changed the index: %v", err)
		}
	}
	applyIndex(t, db, r, map[string][]byte{"a": {1}})
	if !maps.Equal(r.index, saved) || r.root != old {
		t.Fatal("same-value update lost a restored node")
	}
	applyIndex(t, db, r, map[string][]byte{"a": nil})
	if r.root != empty || len(r.index) != 0 {
		t.Fatal("retained deleted nodes")
	}
}

func TestResidentViewBinding(t *testing.T) {
	// Pin an old reader across a commit without forcing an mmap resize.
	db, err := bolt.Open(filepath.Join(t.TempDir(), "views"), 0600, &bolt.Options{InitialMmapSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := seedResident(t, db)
	old := loadIndex(t, db)
	foreign := open(t, filepath.Join(t.TempDir(), "foreign"))
	if seedResident(t, foreign).root != r.root {
		t.Fatal("fixture must have matching roots")
	}
	if err := foreign.View(func(tx *bolt.Tx) error {
		_, err := r.Root(tx)
		return err
	}); !errors.Is(err, corrupt) {
		t.Fatal("accepted a foreign database with the same root")
	}
	read, err := db.Begin(false)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback()
	applyIndex(t, db, r, nil)
	if _, err := r.Root(read); !errors.Is(err, corrupt) {
		t.Fatal("accepted a stale transaction with an unchanged root")
	}
	if err := read.Rollback(); err != nil {
		t.Fatal(err)
	}
	applyIndex(t, db, r, map[string][]byte{"a": {9}})
	if err := db.View(func(tx *bolt.Tx) error {
		for _, index := range []*Resident{old, {}, {db: db, root: r.root}} {
			if _, err := index.Get(tx, []byte("a")); !errors.Is(err, corrupt) {
				return errors.New("accepted a stale or uninitialized index")
			}
		}
		_, err := r.Audit(tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, tx := range []*bolt.Tx{nil, read} {
		if _, err := r.Root(tx); !errors.Is(err, corrupt) {
			t.Fatal("accepted a closed or missing transaction")
		}
	}
}

func TestResidentDurableCorruption(t *testing.T) {
	for name, damage := range map[string]func(*bolt.Tx) error{
		"missing data":   func(tx *bolt.Tx) error { return tx.DeleteBucket(records) },
		"missing meta":   func(tx *bolt.Tx) error { return tx.DeleteBucket(meta) },
		"missing root":   func(tx *bolt.Tx) error { return tx.Bucket(meta).Delete(rootKey) },
		"short root":     func(tx *bolt.Tx) error { return tx.Bucket(meta).Put(rootKey, []byte{1}) },
		"changed root":   func(tx *bolt.Tx) error { return tx.Bucket(meta).Put(rootKey, empty[:]) },
		"missing marker": func(tx *bolt.Tx) error { return tx.Bucket(meta).Delete(layoutMarker) },
		"unknown marker": func(tx *bolt.Tx) error { return tx.Bucket(meta).Put(layoutMarker, []byte("resident/2")) },
		"path marker":    func(tx *bolt.Tx) error { return tx.Bucket(meta).Put(layoutMarker, pathLayout) },
		"nested marker": func(tx *bolt.Tx) error {
			m := tx.Bucket(meta)
			if err := m.Delete(layoutMarker); err != nil {
				return err
			}
			_, err := m.CreateBucket(layoutMarker)
			return err
		},
		"extra path index":   func(tx *bolt.Tx) error { _, err := tx.CreateBucket(paths); return err },
		"extra digest index": func(tx *bolt.Tx) error { _, err := tx.CreateBucket(nodes); return err },
		"missing record":     func(tx *bolt.Tx) error { return tx.Bucket(records).Delete([]byte("a")) },
		"changed record":     func(tx *bolt.Tx) error { return tx.Bucket(records).Put([]byte("a"), []byte{7}) },
		"extra record":       func(tx *bolt.Tx) error { return tx.Bucket(records).Put([]byte("z"), []byte{}) },
		"nested record":      func(tx *bolt.Tx) error { _, err := tx.Bucket(records).CreateBucket([]byte("z")); return err },
	} {
		t.Run(name, func(t *testing.T) {
			db := open(t, filepath.Join(t.TempDir(), "invalid"))
			r := seedResident(t, db)
			if err := db.Update(damage); err != nil {
				t.Fatal(err)
			}
			if err := db.View(func(tx *bolt.Tx) error {
				if _, err := r.Audit(tx); !errors.Is(err, corrupt) {
					return errors.New("live audit missed damaged durable state")
				}
				if got, err := LoadResident(tx); got != nil || !errors.Is(err, corrupt) {
					return errors.New("rebuilt from damaged durable state")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestResidentNodeAuthentication(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "nodes"))
	seedResident(t, db)
	key := []byte("a")
	want := leaf(hash('K', key), []byte{1})
	id := hash('L', want.encode()[1:])
	for name, damage := range map[string]func(*Resident){
		"missing":  func(r *Resident) { delete(r.index, id) },
		"value":    func(r *Resident) { n := want; n.child[0][0] ^= 1; r.index[id] = n },
		"unused":   func(r *Resident) { n := want; n.child[1][0] = 1; r.index[id] = n },
		"depth":    func(r *Resident) { n := want; n.depth += 256; r.index[id] = n },
		"branch":   func(r *Resident) { n := r.index[r.root]; n.child[0] = empty; r.index[r.root] = n },
		"no root":  func(r *Resident) { delete(r.index, r.root) },
		"no index": func(r *Resident) { r.index = nil },
	} {
		t.Run(name, func(t *testing.T) {
			r := loadIndex(t, db)
			damage(r)
			err := db.Update(func(tx *bolt.Tx) error {
				_, get := r.Get(tx, key)
				_, _, proof := r.Prove(tx, key)
				_, audit := r.Audit(tx)
				_, preview := r.Preview(tx, map[string][]byte{"a": {7}})
				// Removing b promotes its sibling a, which must be authenticated.
				_, apply := r.Apply(tx, map[string][]byte{"b": nil})
				for i, e := range []error{get, proof, audit, preview, apply} {
					if !errors.Is(e, corrupt) {
						return fmt.Errorf("operation %d accepted damaged node: %v", i, e)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	r := loadIndex(t, db)
	r.index[digest{1}] = want
	if err := db.View(func(tx *bolt.Tx) error {
		_, err := r.Audit(tx)
		return err
	}); !errors.Is(err, corrupt) {
		t.Fatal("accepted an orphaned node")
	}
}

func TestResidentRecordAuthentication(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "raw"))
	r := seedResident(t, db)
	abort := errors.New("rollback")
	for _, key := range []string{"a", "z"} {
		for _, damage := range []string{"replace", "missing", "nested"} {
			if key == "z" && damage == "missing" {
				continue
			}
			err := db.Update(func(tx *bolt.Tx) error {
				data, k := tx.Bucket(records), []byte(key)
				if err := data.Delete(k); err != nil {
					return err
				}
				switch damage {
				case "replace":
					if err := data.Put(k, []byte{7}); err != nil {
						return err
					}
				case "nested":
					if _, err := data.CreateBucket(k); err != nil {
						return err
					}
				}
				edits := map[string][]byte{key: {1}}
				_, get := r.Get(tx, k)
				_, _, proof := r.Prove(tx, k)
				_, preview := r.Preview(tx, edits)
				_, apply := r.Apply(tx, edits)
				for i, e := range []error{get, proof, preview, apply} {
					if !errors.Is(e, corrupt) {
						return fmt.Errorf("operation %d accepted %s for %q: %v", i, damage, key, e)
					}
				}
				return abort
			})
			if !errors.Is(err, abort) {
				t.Fatal(err)
			}
		}
	}
}
