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

func open(t testing.TB, path string) *bolt.DB {
	t.Helper()
	db, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func apply(t testing.TB, db *bolt.DB, changes map[string][]byte, audit bool) digest {
	t.Helper()
	var root digest
	err := db.Update(func(tx *bolt.Tx) error {
		var err error
		root, err = Apply(tx, changes)
		if err != nil {
			return err
		}
		if audit {
			actual, err := Audit(tx)
			if err != nil {
				return err
			}
			if actual != root {
				return errors.New("audit mismatch")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestVectors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tree")
	db := open(t, path)
	roots := []string{
		"8f580cb16ad6df58cc2a7753f7d9493b46461989c415316f0eb75d4caf12d6a6",
		"6fdde90a109d1aef3752dfd83a424dc21121300875454d9a87c3781759d71e65",
		"31d13905883c27bce658daed1a5a19e0007180ffc72055494736fab696e98a39",
		"5677b77d0d7684a07d23c2dbd7575c64ee8dbdb527402e7324b44f83cd6d406e",
		"e206e285f815a4cfadd6ed99013f7413ed9317a2969d49beca201f216be0b575",
	}
	values := []string{"", "v", "123", "0"}
	check := func(i int, m map[string][]byte) {
		root := apply(t, db, m, true)
		if fmt.Sprintf("%x", root) != roots[i] {
			t.Fatalf("step %d: %x", i, root)
		}
	}
	check(0, nil)
	for i, v := range values {
		check(i+1, map[string][]byte{string("abcd"[i]): []byte(v)})
	}
	aborted := errors.New("rollback")
	err := db.Update(func(tx *bolt.Tx) error {
		if _, err := Apply(tx, map[string][]byte{"b": nil, "e": {3}}); err != nil {
			return err
		}
		return aborted
	})
	if !errors.Is(err, aborted) {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(t, path)
	check(4, nil)
	for i := 3; i >= 0; i-- {
		check(i, map[string][]byte{string("abcd"[i]): nil})
	}
	for i := 3; i >= 0; i-- {
		apply(t, db, map[string][]byte{string("abcd"[i]): []byte(values[i])}, true)
	}
	check(4, map[string][]byte{"absent": nil})
}

func TestMixedEdits(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "mixed"))
	r := rand.New(rand.NewSource(16))
	model := map[string][]byte{}
	for range 80 {
		changes := map[string][]byte{}
		for range 15 {
			key := string([]byte{byte(r.Intn(70))})
			switch r.Intn(4) {
			case 0:
				changes[key] = nil
			case 1:
				changes[key] = []byte{}
			default:
				changes[key] = []byte{byte(r.Intn(256))}
			}
			model[key] = changes[key]
		}
		apply(t, db, changes, true)
		err := db.View(func(tx *bolt.Tx) error {
			for k, want := range model {
				got, err := Get(tx, []byte(k))
				if err != nil || !bytes.Equal(got, want) || (got == nil) != (want == nil) {
					return fmt.Errorf("key %x: got %#v, want %#v (error %v)", k, got, want, err)
				}
			}
			_, err := Audit(tx)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCorruption(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "tree"))
	root := apply(t, db, map[string][]byte{"a": {1}, "b": {2}}, true)
	for _, tc := range []struct {
		name        string
		bucket, key []byte
		orphan      bool
	}{
		{"record", records, []byte("a"), false},
		{"branch", nodes, root[:], false},
		{"root", meta, rootKey, false},
		{"orphan", nodes, []byte("unused"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.Begin(true)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := tx.Bucket(tc.bucket).Put(tc.key, []byte{42}); err != nil {
				t.Fatal(err)
			}
			if _, err := Audit(tx); err == nil {
				t.Error("accepted corrupt tree")
			}
			if !tc.orphan {
				if _, err := Get(tx, []byte("a")); err == nil {
					t.Error("accepted corrupt lookup")
				}
				if _, err := Apply(tx, map[string][]byte{"a": nil}); err == nil {
					t.Error("accepted corrupt update")
				}
			}
		})
	}
}

func BenchmarkTree(b *testing.B) {
	for _, size := range []int{1000, 10000, 100000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			db := open(b, filepath.Join(b.TempDir(), "tree"))
			key := func(i int) string { return fmt.Sprintf("%016x", i) }
			value := make([]byte, 41)
			fixture := map[string][]byte{}
			for i := range size {
				fixture[key(i)] = value
			}
			apply(b, db, fixture, false)
			for _, audit := range []bool{false, true} {
				name := "incremental"
				if audit {
					name = "incremental+full-audit"
				}
				b.Run(name, func(b *testing.B) {
					from, to := key(0), key(size)
					b.ReportAllocs()
					for b.Loop() {
						apply(b, db, map[string][]byte{from: nil, to: value}, audit)
						from, to = to, from
					}
					if from != key(0) {
						apply(b, db, map[string][]byte{from: nil, to: value}, false)
					}
				})
			}
		})
	}
}

func TestTouchedRecordsOnly(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "tree"))
	apply(t, db, map[string][]byte{"a": {1}, "b": {2}}, true)
	tx, err := db.Begin(true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := tx.Bucket(records).Delete([]byte("b")); err != nil {
		t.Fatal(err)
	}
	if got, err := Get(tx, []byte("a")); err != nil || !bytes.Equal(got, []byte{1}) {
		t.Fatalf("unexpected lookup %x: %v", got, err)
	}
	if _, err := Apply(tx, map[string][]byte{"a": {3}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(tx, []byte("b")); err == nil {
		t.Error("accepted missing record")
	}
	if _, err := Audit(tx); err == nil {
		t.Error("accepted missing record during audit")
	}
}

func TestBitBoundaries(t *testing.T) {
	var ones digest
	for i := range ones {
		ones[i] = 255
	}
	for d := range 256 {
		altered := ones
		altered[d/8] ^= byte(1 << (7 - d%8))
		if common(ones, altered) != d || bit(ones, d) != 1 || bit(altered, d) != 0 || prefix(ones, d) != prefix(altered, d) || common(ones, prefix(ones, d)) != d {
			t.Fatalf("incorrect path handling at bit %d", d)
		}
	}
}

func TestApplyOwnsRecordBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tree")
	db := open(t, path)
	input := []byte("test")
	err := db.Update(func(tx *bolt.Tx) error {
		if _, err := Apply(tx, map[string][]byte{"key": input}); err != nil {
			return err
		}
		clear(input)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = open(t, path)
	err = db.View(func(tx *bolt.Tx) error {
		value, err := Get(tx, []byte("key"))
		if err != nil {
			return err
		}
		if string(value) != "test" {
			return errors.New("record mutated after apply")
		}
		clear(value)
		_, err = Audit(tx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
