package qtree

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func checkReadOnly(t *testing.T, read func([]byte) ([]byte, error), key, want []byte, wantErr error) {
	t.Helper()
	got, err := read(key)
	if !errors.Is(err, wantErr) || (got == nil) != (want == nil) || !bytes.Equal(got, want) {
		t.Fatalf("key of length %d returned %x, %v, want %x, %v", len(key), got, err, want, wantErr)
	}
	if len(got) > 0 {
		got[0] ^= 1
	}
}

func TestResidentReadOnlyAuthentication(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "auth"))
	r := seedResident(t, db)
	applyIndex(t, db, r, map[string][]byte{"zero": {}})
	a, missing := []byte("a"), []byte("missing")
	if err := db.View(func(tx *bolt.Tx) error {
		read := r.ReadOnly(tx)
		checkReadOnly(t, read, nil, nil, badKey)
		checkReadOnly(t, read, a, []byte{1}, nil)
		checkReadOnly(t, read, []byte("zero"), []byte{}, nil)
		checkReadOnly(t, read, missing, nil, nil)
		checkReadOnly(t, read, make([]byte, bolt.MaxKeySize), nil, nil)
		checkReadOnly(t, read, make([]byte, bolt.MaxKeySize+1), nil, badKey)
		checkReadOnly(t, read, a, []byte{1}, nil)

		// A warm lookup must still reject a malformed leaf and a bad
		// absence path. Mutate only the private derived index.
		n := leaf(hash('K', a), []byte{1})
		raw := n.encode()
		id := hash(raw[0], raw[1:])
		if r.index[id] != n {
			t.Fatal("missing fixture leaf")
		}
		bad := n
		bad.child[1][0] = 1
		r.index[id] = bad
		checkReadOnly(t, read, a, nil, corrupt)
		r.index[id] = n
		root := r.root
		branch := r.index[root]
		bad = branch
		bad.child[0] = bad.child[1]
		r.index[root] = bad
		checkReadOnly(t, read, missing, nil, corrupt)
		delete(r.index, root)
		checkReadOnly(t, read, a, nil, corrupt)
		r.index[root] = branch
		r.root = empty
		checkReadOnly(t, read, a, nil, corrupt)
		r.root = root
		checkReadOnly(t, read, a, []byte{1}, nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestResidentReadOnlyLifetime(t *testing.T) {
	db, err := bolt.Open(filepath.Join(t.TempDir(), "views"), 0600, &bolt.Options{InitialMmapSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := seedResident(t, db)
	a := []byte("a")
	checkReadOnly(t, r.ReadOnly(nil), a, nil, corrupt)
	foreign := open(t, filepath.Join(t.TempDir(), "other"))
	if seedResident(t, foreign).root != r.root {
		t.Fatal("expected equal roots")
	}
	if err := foreign.View(func(tx *bolt.Tx) error {
		checkReadOnly(t, r.ReadOnly(tx), a, nil, corrupt)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		checkReadOnly(t, r.ReadOnly(tx), a, nil, corrupt)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	read := r.ReadOnly(tx)
	checkReadOnly(t, read, a, []byte{1}, nil)
	checkReadOnly(t, (*Resident)(nil).ReadOnly(tx), a, nil, corrupt)
	var closed, unused func([]byte) ([]byte, error)
	if err := db.View(func(other *bolt.Tx) error {
		if other.ID() != tx.ID() || other == tx {
			t.Fatal("expected different transactions at the same version")
		}
		closed = r.ReadOnly(other)
		unused = r.ReadOnly(other)
		checkReadOnly(t, closed, a, []byte{1}, nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	checkReadOnly(t, closed, a, nil, corrupt)
	checkReadOnly(t, closed, nil, nil, badKey)
	checkReadOnly(t, unused, a, nil, corrupt)
	checkReadOnly(t, unused, nil, nil, badKey)
	checkReadOnly(t, read, a, []byte{1}, nil)
	root := r.root
	if applyIndex(t, db, r, nil) != root {
		t.Fatal("expected an unchanged root")
	}
	checkReadOnly(t, read, a, nil, corrupt)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	checkReadOnly(t, read, a, nil, corrupt)
	if err := db.View(func(fresh *bolt.Tx) error {
		checkReadOnly(t, r.ReadOnly(fresh), a, []byte{1}, nil)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, get := range []func([]byte) ([]byte, error){read, closed, unused} {
		checkReadOnly(t, get, a, nil, corrupt)
		checkReadOnly(t, get, nil, nil, badKey)
	}
}

func TestResidentReadOnlyCorruption(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		damage    func(*bolt.Tx) error
	}{
		{"missing", "a", func(tx *bolt.Tx) error { return tx.Bucket(records).Delete([]byte("a")) }},
		{"changed", "a", func(tx *bolt.Tx) error { return tx.Bucket(records).Put([]byte("a"), []byte{9}) }},
		{"extra", "z", func(tx *bolt.Tx) error { return tx.Bucket(records).Put([]byte("z"), []byte{}) }},
		{"nested", "z", func(tx *bolt.Tx) error { _, err := tx.Bucket(records).CreateBucket([]byte("z")); return err }},
		{"missing bucket", "", func(tx *bolt.Tx) error { return tx.DeleteBucket(records) }},
		{"different layout", "", func(tx *bolt.Tx) error { _, err := tx.CreateBucket(paths); return err }},
		{"missing root", "", func(tx *bolt.Tx) error { return tx.Bucket(meta).Delete(rootKey) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := open(t, filepath.Join(t.TempDir(), "damaged"))
			r := seedResident(t, db)
			if err := db.Update(tc.damage); err != nil {
				t.Fatal(err)
			}
			if err := db.View(func(tx *bolt.Tx) error {
				read := r.ReadOnly(tx)
				checkReadOnly(t, read, nil, nil, badKey)
				key := []byte("b")
				if tc.key != "" {
					checkReadOnly(t, read, key, []byte{2}, nil)
					key = []byte(tc.key)
				}
				checkReadOnly(t, read, key, nil, corrupt)
				checkReadOnly(t, func(k []byte) ([]byte, error) { return r.Get(tx, k) }, key, nil, corrupt)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Each operation opens a new view and authenticates one present coin and
// two absent keys. This isolates tree access from signatures and commit.
func BenchmarkResidentReadOnly(b *testing.B) {
	db := open(b, filepath.Join(b.TempDir(), "lookup"))
	r := residentDatabase(b, db)
	keys := [][]byte{make([]byte, 37), make([]byte, 33), make([]byte, 37)}
	keys[0][0], keys[1][0], keys[2][0], keys[2][1] = 'C', 'I', 'C', 1
	applyIndex(b, db, r, map[string][]byte{string(keys[0]): make([]byte, 57)})
	for _, name := range []string{"Get", "ReadOnly"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := db.View(func(tx *bolt.Tx) error {
					read := func(key []byte) ([]byte, error) { return r.Get(tx, key) }
					if name == "ReadOnly" {
						read = r.ReadOnly(tx)
					}
					for i, k := range keys {
						got, err := read(k)
						if err != nil || (got != nil) != (i == 0) {
							b.Fatalf("lookup %d failed: %v", i, err)
						}
					}
					return nil
				}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
