package qtree

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func scanTestRows(count int) snapshotScan {
	return func(visit func([]byte, []byte) error) error {
		var key [4]byte
		var value [2]byte
		for i := range count {
			binary.BigEndian.PutUint32(key[:], uint32(i))
			binary.LittleEndian.PutUint16(value[:], uint16(i))
			// Both buffers are borrowed only for the duration of visit.
			if err := visit(key[:], value[:i%3]); err != nil {
				return err
			}
		}
		return nil
	}
}

func compareSnapshotBuckets(t *testing.T, a, b *bolt.DB) {
	t.Helper()
	err := a.View(func(x *bolt.Tx) error {
		return b.View(func(y *bolt.Tx) error {
			for _, name := range [][]byte{meta, records, paths} {
				left, right := x.Bucket(name).Cursor(), y.Bucket(name).Cursor()
				k, v := left.First()
				l, w := right.First()
				for k != nil || l != nil {
					if k == nil || l == nil || !bytes.Equal(k, l) || !bytes.Equal(v, w) {
						return fmt.Errorf("different %s entries at %x and %x", name, k, l)
					}
					k, v = left.Next()
					l, w = right.Next()
				}
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRebuildSnapshotMatchesIncremental(t *testing.T) {
	for _, page := range []int{4096, 16384} {
		// A nonempty tree has 2*N-1 nodes. Cross both the node batch
		// boundary and the independent raw record batch boundary.
		for _, count := range []int{0, 1, 2, 2048, 2049, 4095, 4096, 4097} {
			t.Run(fmt.Sprintf("page-%d/records-%d", page, count), func(t *testing.T) {
				dir := t.TempDir()
				ref := layoutDatabase(t, filepath.Join(dir, "reference"), page, true)
				path := filepath.Join(dir, "restored")
				db := layoutDatabase(t, path, page, false)
				scan := scanTestRows(count)
				model := make(map[string][]byte)
				if err := scan(func(k, v []byte) error {
					model[string(k)] = bytes.Clone(v)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				want := apply(t, ref, model, true)
				if err := RebuildSnapshot(db, count, scan, want); err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				db = open(t, path)
				key := func(i int) string { return string(binary.BigEndian.AppendUint32(nil, uint32(i))) }
				keys := []string{key(0), key(1), key(count / 2), key(count), "absent"}
				check := func() {
					compareSnapshotBuckets(t, ref, db)
					a := layoutProofs(t, ref, nil, want, keys, model)
					b := layoutProofs(t, db, nil, want, keys, model)
					if !reflect.DeepEqual(a, b) {
						t.Fatal("proofs differ")
					}
				}
				check()
				edits := map[string][]byte{key(0): nil, key(1): {42}, "new": {9}}
				delete(model, key(0))
				model[key(1)], model["new"] = edits[key(1)], edits["new"]
				want = apply(t, ref, edits, true)
				if apply(t, db, edits, true) != want {
					t.Fatal("different root after editing the rebuilt tree")
				}
				check()
			})
		}
	}
}

func requireIncomplete(t *testing.T, db *bolt.DB) {
	t.Helper()
	if err := db.View(func(tx *bolt.Tx) error {
		if _, err := Root(tx); err == nil {
			return errors.New("incomplete root visible")
		}
		if _, err := Audit(tx); err == nil {
			return errors.New("incomplete tree passed audit")
		}
		if _, err := Preview(tx, nil); err == nil {
			return errors.New("incomplete tree usable for preview")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRebuildSnapshotInterrupted(t *testing.T) {
	const count = 4097
	scan := scanTestRows(count)
	want, err := SnapshotRoot(count, scan)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("interrupted write")
	// Interrupt both raw batches, all three path batches and the final
	// root transaction after its writes but before commit.
	for cut := 2; cut <= 7; cut++ {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "partial")
			db := open(t, path)
			calls := 0
			writer := snapshotWriter{update: func(write func(*bolt.Tx) error) error {
				calls++
				return db.Update(func(tx *bolt.Tx) error {
					if err := write(tx); err != nil {
						return err
					}
					if calls == cut {
						return stop
					}
					return nil
				})
			}}
			if err := writer.build(count, scan, want); !errors.Is(err, stop) {
				t.Fatal("missing interruption", err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db = open(t, path)
			requireIncomplete(t, db)
			if err := RebuildSnapshot(db, count, scan, want); err == nil {
				t.Fatal("reused a partial database")
			}
			requireIncomplete(t, db)
		})
	}
	fresh := open(t, filepath.Join(t.TempDir(), "fresh"))
	if err := RebuildSnapshot(fresh, count, scan, want); err != nil {
		t.Fatal(err)
	}
	if err := fresh.View(func(tx *bolt.Tx) error {
		got, err := Audit(tx)
		if err != nil || got != want {
			return errors.New("fresh retry failed audit")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRebuildSnapshotRejectsExistingDatabase(t *testing.T) {
	for _, name := range [][]byte{records, paths, nodes, meta, []byte("unrelated")} {
		t.Run(string(name), func(t *testing.T) {
			db := open(t, filepath.Join(t.TempDir(), "tree"))
			if err := db.Update(func(tx *bolt.Tx) error {
				b, err := tx.CreateBucket(name)
				if err != nil {
					return err
				}
				return b.Put([]byte("keep"), []byte("original"))
			}); err != nil {
				t.Fatal(err)
			}
			before := db.Stats().TxStats
			if err := RebuildSnapshot(db, 0, scanTestRows(0), empty); err == nil {
				t.Fatal("overwrote a preexisting bucket")
			}
			after := db.Stats().TxStats
			if after.GetWrite() != before.GetWrite() {
				t.Fatal("modified an existing database")
			}
		})
	}
}

func TestRebuildSnapshotRejectsLateFailure(t *testing.T) {
	const count = 4097
	scan := scanTestRows(count)
	want, err := SnapshotRoot(count, scan)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wrong root", "duplicate across batches"} {
		t.Run(name, func(t *testing.T) {
			db := open(t, filepath.Join(t.TempDir(), "tree"))
			input := scan
			root := want
			switch name {
			case "wrong root":
				root[0] ^= 1
			case "duplicate across batches":
				input = func(visit func([]byte, []byte) error) error {
					return scan(func(k, v []byte) error {
						if binary.BigEndian.Uint32(k) == 4096 {
							// Even if the caller ignores this duplicate and offers
							// the correct last row, the import must fail.
							_ = visit(binary.BigEndian.AppendUint32(nil, 4095), v)
						}
						return visit(k, v)
					})
				}
			}
			if err := RebuildSnapshot(db, count, input, root); err == nil {
				t.Fatal("accepted invalid input")
			}
			requireIncomplete(t, db)
		})
	}
}

func TestRebuildSnapshotLimitsRawBytes(t *testing.T) {
	var key [1]byte
	value := make([]byte, 32<<20)
	scan := func(visit func([]byte, []byte) error) error {
		return visit(key[:], value)
	}
	// Count, order and commitment are valid. The key plus value exceeds
	// the raw record budget by one byte.
	root, err := SnapshotRoot(1, scan)
	if err != nil {
		t.Fatal(err)
	}
	db := open(t, filepath.Join(t.TempDir(), "tree"))
	if err := RebuildSnapshot(db, 1, scan, root); err == nil {
		t.Fatal("accepted a record outside the byte budget")
	}
	requireIncomplete(t, db)
}

func TestRebuildSnapshotRequiresDiskAudit(t *testing.T) {
	scan := scanTestRows(2049)
	want, err := SnapshotRoot(2049, scan)
	if err != nil {
		t.Fatal(err)
	}
	db := open(t, filepath.Join(t.TempDir(), "tree"))
	if err := RebuildSnapshot(db, 2049, scan, want); err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(paths)
		first, v := b.Cursor().First()
		damaged := bytes.Clone(v)
		damaged[len(damaged)-1] ^= 1
		return b.Put(first, damaged)
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.View(func(tx *bolt.Tx) error {
		if root, err := Root(tx); err != nil || root != want {
			return errors.New("test changed the recorded root")
		}
		if _, err := Audit(tx); err == nil {
			return errors.New("accepted a damaged on-disk path")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
