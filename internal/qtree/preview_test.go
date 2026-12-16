package qtree

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestPreviewMatchesApply(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "preview.db"))
	r := rand.New(rand.NewSource(92))
	before := empty
	for round := 0; round < 102; round++ {
		edits := make(map[string][]byte)
		if round == 0 {
			edits = map[string][]byte{"a": {1}, "b": {}, "absent": nil}
		} else if round == 1 {
			edits = map[string][]byte{"a": nil, "b": nil}
		} else {
			for i := 0; i < 25; i++ {
				key := string([]byte{byte(r.Intn(90))})
				switch r.Intn(4) {
				case 0:
					edits[key] = nil
				case 1:
					edits[key] = []byte{}
				default:
					edits[key] = []byte{byte(r.Intn(256))}
				}
			}
		}
		var predicted digest
		if err := db.View(func(tx *bolt.Tx) error {
			var err error
			predicted, err = Preview(tx, edits)
			if err != nil {
				return err
			}
			root, err := Root(tx)
			if err != nil || root != before {
				return errors.New("preview changed published root")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		got := apply(t, db, edits, true)
		if predicted != got || (round == 1 && predicted != empty) {
			t.Fatalf("round %d: predicted %x, committed %x", round, predicted, got)
		}
		before = got
	}
}

func TestPreviewRejectsInvalidEdits(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "preview.db"))
	root := apply(t, db, map[string][]byte{"a": {1}, "b": {2}}, true)
	tx, err := db.Begin(true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, key := range []string{"", string(make([]byte, bolt.MaxKeySize+1))} {
		if _, err = Preview(tx, map[string][]byte{key: {1}}); !errors.Is(err, badKey) {
			t.Fatal("invalid key accepted")
		}
	}
	edits := map[string][]byte{"a": nil, "c": {3}}
	if _, err = Preview(tx, edits); err != nil {
		t.Fatal(err)
	}
	if got, err := Get(tx, []byte("a")); err != nil || !bytes.Equal(got, []byte{1}) {
		t.Fatal("preview mutated record")
	}
	if got, err := Audit(tx); err != nil || got != root {
		t.Fatal("preview changed tree")
	}
	if _, err = tx.Bucket(records).CreateBucket([]byte("unexpected")); err != nil {
		t.Fatal(err)
	}
	if _, err = Preview(tx, map[string][]byte{"unexpected": {3}}); !errors.Is(err, corrupt) {
		t.Fatal("nested bucket accepted as an absent record")
	}
	if err = tx.Bucket(nodes).Put(root[:], []byte{0}); err != nil {
		t.Fatal(err)
	}
	if _, err = Preview(tx, edits); !errors.Is(err, corrupt) {
		t.Fatal("accepted corrupt path")
	}
}

// Compare identical block-shaped changes against a pinned populated tree.
// Neither benchmark commits its transaction.
func BenchmarkPreview(b *testing.B) {
	db := open(b, filepath.Join(b.TempDir(), "bench.db"))
	seed := make(map[string][]byte)
	edits := make(map[string][]byte)
	for i := 0; i < 4096; i++ {
		seed[fmt.Sprintf("C%036d", i)] = bytes.Repeat([]byte{1}, 57)
	}
	for i := 0; i < 128; i++ {
		edits[fmt.Sprintf("C%036d", i)] = nil
		edits[fmt.Sprintf("C%036d", i+4096)] = bytes.Repeat([]byte{2}, 57)
		edits[fmt.Sprintf("I%032d", i)] = []byte{1}
	}
	apply(b, db, seed, false)
	for _, write := range []bool{true, false} {
		name := "read-only"
		if write {
			name = "apply-and-rollback"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				tx, err := db.Begin(write)
				if err != nil {
					b.Fatal(err)
				}
				_, err = updateRoot(tx, edits, write)
				if closeErr := tx.Rollback(); err != nil || closeErr != nil {
					b.Fatal(err, closeErr)
				}
			}
		})
	}
}

func TestSkipUnpublishedPaths(t *testing.T) {
	const size = 1024
	b := newBatch(nil)
	root := empty
	changes := make(map[string][]byte, size)
	for i := range size {
		k := fmt.Sprintf("prefix-%05d", i)
		v := []byte{byte(i)}
		changes[k] = v
		var err error
		root, err = b.update(root, edit{path: hash('K', []byte(k)), after: v}, 0)
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(b.staged) != 2*size-1 || len(b.retired) != 0 {
		t.Fatalf("staged %d, retired %d", len(b.staged), len(b.retired))
	}
	db := open(t, filepath.Join(t.TempDir(), "changes.db"))
	if got := apply(t, db, changes, true); got != root {
		t.Fatal("staged tree differs from audited tree")
	}
	// An identical edit restores the original leaf. A later edit
	// through a shared path must still persist correctly.
	changed := apply(t, db, map[string][]byte{"prefix-00000": {0}, "prefix-00001": {0}}, true)
	if changed == root {
		t.Fatal("lost a shared-path edit")
	}
}

func TestRestoredNodeRetainsSnapshotDeletion(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "retired.db"))
	raw := []byte{5}
	root := apply(t, db, map[string][]byte{"k": raw}, true)
	err := db.Update(func(tx *bolt.Tx) error {
		b := newBatch(tx.Bucket(nodes))
		original, err := b.read(root)
		if err != nil {
			return err
		}
		b.retire(root)
		if _, err := b.read(root); !errors.Is(err, corrupt) {
			t.Fatal("retired snapshot node remained visible")
		}
		if b.save(original) != root {
			t.Fatal("changed restored digest")
		}
		// Each batch may flush once. Use a second batch on the
		// same snapshot to exercise removal after restoration.
		if err := b.flush(); err != nil {
			return err
		}
		if !bytes.Equal(b.tree.Get(root[:]), original.encode()) {
			t.Fatal("lost restored node")
		}
		b = newBatch(tx.Bucket(nodes))
		b.retire(root)
		b.save(original)
		b.retire(root)
		if err := b.flush(); err != nil {
			return err
		}
		if b.tree.Get(root[:]) != nil {
			t.Fatal("resurrected removed node")
		}
		if err := tx.Bucket(records).Delete([]byte("k")); err != nil {
			return err
		}
		if err := tx.Bucket(meta).Put(rootKey, empty[:]); err != nil {
			return err
		}
		_, err = Audit(tx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
