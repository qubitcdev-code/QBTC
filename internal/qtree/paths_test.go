package qtree

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestIncomingPrefixEncoding(t *testing.T) {
	var path digest
	path[0], path[1], path[31] = 0xa5, 0xfe, 0xa6
	for _, v := range []struct {
		bits int
		want []byte
	}{
		{0, []byte{0x80}}, {1, []byte{0xc0}}, {2, []byte{0xa0}},
		{7, []byte{0xa5}}, {8, []byte{0xa5, 0x80}}, {9, []byte{0xa5, 0xc0}},
		{255, append(bytes.Clone(path[:31]), 0xa7)}, {256, append(bytes.Clone(path[:]), 0x80)},
	} {
		if got := incoming(path, v.bits); got != string(v.want) {
			t.Fatalf("%d bits: %x, want %x", v.bits, got, v.want)
		}
	}
	var zero digest
	seen := map[string]bool{}
	for d := 0; d <= 256; d++ {
		k := incoming(zero, d)
		if seen[k] || len(k) != d/8+1 {
			t.Fatalf("ambiguous location at %d", d)
		}
		seen[k] = true
	}
}

// Exercise both 256-bit child slots directly with synthetic paths.
func TestDeepestPathSplitAndPromotion(t *testing.T) {
	db := layoutDatabase(t, filepath.Join(t.TempDir(), "paths.db"), 4096, true)
	var left, right digest
	right[31] = 1
	for _, drop := range []digest{left, right} {
		tx, err := db.Begin(true)
		if err != nil {
			t.Fatal(err)
		}
		tree := tx.Bucket(paths)
		root := empty
		for i, change := range []edit{
			{path: left, after: []byte{7}},
			{path: right, after: []byte{7}},
			{path: drop, before: []byte{7}},
		} {
			b := batch{tree: tree, byPath: true, pending: make(map[string]*locatedNode)}
			root, err = b.update(root, change, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err = b.flush(); err != nil {
				t.Fatal(err)
			}
			n, err := decode(tree.Get([]byte{0x80}), root)
			if err != nil {
				t.Fatal(err)
			}
			if i == 1 {
				if n.depth != 255 {
					t.Fatal("missing final branch")
				}
				for side, k := range []digest{left, right} {
					if got, e := decode(tree.Get([]byte(incoming(k, 256))), n.child[side]); e != nil || got != leaf(k, []byte{7}) {
						t.Fatal("wrong final edge")
					}
				}
			}
			if i == 2 && (n.depth != 256 || n.path == drop || tree.Get([]byte(incoming(left, 256))) != nil || tree.Get([]byte(incoming(right, 256))) != nil) {
				t.Fatal("promotion retained an obsolete slot")
			}
		}
		if err = tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLayoutSelection(t *testing.T) {
	for _, current := range []bool{false, true} {
		db := layoutDatabase(t, filepath.Join(t.TempDir(), "index.db"), 4096, current)
		apply(t, db, map[string][]byte{"a": {1}}, true)
		if err := db.Update(InitPaths); !errors.Is(err, corrupt) {
			t.Fatal("changed an existing layout")
		}
		tx, err := db.Begin(true)
		if err != nil {
			t.Fatal(err)
		}
		if (tx.Bucket(nodes) == nil) != current || (tx.Bucket(paths) != nil) != current {
			t.Fatal("wrong layout")
		}
		if err = tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		for i, change := range []func(*bolt.Tx) error{
			func(tx *bolt.Tx) error {
				other := paths
				if current {
					other = nodes
				}
				_, err := tx.CreateBucket(other)
				return err
			},
			func(tx *bolt.Tx) error {
				if current {
					return tx.Bucket(meta).Delete(layoutMarker)
				}
				return tx.Bucket(meta).Put(layoutMarker, pathLayout)
			},
			func(tx *bolt.Tx) error { return tx.Bucket(meta).Put(layoutMarker, []byte("paths/2")) },
			func(tx *bolt.Tx) error { return tx.Bucket(meta).Put(layoutMarker, nil) },
			func(tx *bolt.Tx) error {
				if current {
					return tx.DeleteBucket(paths)
				}
				return tx.DeleteBucket(nodes)
			},
			func(tx *bolt.Tx) error { return tx.DeleteBucket(meta) },
			func(tx *bolt.Tx) error { return tx.DeleteBucket(records) },
			func(tx *bolt.Tx) error {
				m := tx.Bucket(meta)
				if err := m.Delete(layoutMarker); err != nil {
					return err
				}
				_, err := m.CreateBucket(layoutMarker)
				return err
			},
		} {
			t.Run(fmt.Sprintf("paths=%v/case=%d", current, i), func(t *testing.T) {
				tx, err := db.Begin(true)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if err = change(tx); err != nil {
					t.Fatal(err)
				}
				if _, err = Audit(tx); !errors.Is(err, corrupt) {
					t.Fatal("bad layout audited", err)
				}
				if _, err = Apply(tx, map[string][]byte{"b": {2}}); !errors.Is(err, corrupt) {
					t.Fatal("bad layout accepted a write", err)
				}
			})
		}
	}
}

func TestLegacyPromotionRequiresAuthenticatedSibling(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "digest.db"))
	root := apply(t, db, map[string][]byte{"a": {1}, "b": {2}}, true)
	for _, mode := range []string{"missing", "wrong digest"} {
		t.Run(mode, func(t *testing.T) {
			tx, err := db.Begin(true)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			tree := tx.Bucket(nodes)
			n, err := decode(tree.Get(root[:]), root)
			if err != nil {
				t.Fatal(err)
			}
			side := bit(hash('K', []byte("b")), n.depth)
			id := n.child[side]
			if mode == "missing" {
				err = tree.Delete(id[:])
			} else {
				err = tree.Put(id[:], bytes.Clone(tree.Get(n.child[1-side][:])))
			}
			if err != nil {
				t.Fatal(err)
			}
			edits := map[string][]byte{"a": nil}
			if _, err = Preview(tx, edits); !errors.Is(err, corrupt) {
				t.Fatal("preview ignored corrupt sibling", err)
			}
			if _, err = Apply(tx, edits); !errors.Is(err, corrupt) {
				t.Fatal("write promoted corrupt sibling", err)
			}
		})
	}
}

func TestPathCorruption(t *testing.T) {
	db := layoutDatabase(t, filepath.Join(t.TempDir(), "paths.db"), 4096, true)
	// a and b have a compressed parent. c splits above it.
	apply(t, db, map[string][]byte{"a": {1}, "b": {2}}, true)
	withTx := func(t *testing.T) *bolt.Tx {
		t.Helper()
		tx, err := db.Begin(true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tx.Rollback() })
		return tx
	}
	reject := func(t *testing.T, tx *bolt.Tx, changes map[string][]byte) {
		t.Helper()
		if _, err := Audit(tx); !errors.Is(err, corrupt) {
			t.Fatal("audited damaged slots", err)
		}
		if _, err := Preview(tx, changes); !errors.Is(err, corrupt) {
			t.Fatal("preview ignored damaged path", err)
		}
		if _, err := Apply(tx, changes); !errors.Is(err, corrupt) {
			t.Fatal("write ignored damaged path", err)
		}
	}
	for _, mode := range []string{"missing", "other-child", "malformed", "promotion"} {
		t.Run(mode, func(t *testing.T) {
			tx := withTx(t)
			tree := tx.Bucket(paths)
			root, err := Root(tx)
			if err != nil {
				t.Fatal(err)
			}
			n, err := decode(tree.Get([]byte{0x80}), root)
			if err != nil {
				t.Fatal(err)
			}
			a, b := []byte(incoming(hash('K', []byte("a")), n.depth+1)), []byte(incoming(hash('K', []byte("b")), n.depth+1))
			changes := map[string][]byte{"a": {3}}
			switch mode {
			case "missing":
				err = tree.Delete(a)
			case "other-child":
				err = tree.Put(a, bytes.Clone(tree.Get(b)))
			case "malformed":
				err = tree.Put(a, []byte{'L'})
			case "promotion":
				err = tree.Delete(b)
				changes["a"] = nil
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode != "promotion" {
				if _, _, err = Prove(tx, []byte("a")); !errors.Is(err, corrupt) {
					t.Fatal("proved damaged node")
				}
				if _, err = Get(tx, []byte("a")); !errors.Is(err, corrupt) {
					t.Fatal("read damaged node")
				}
			}
			reject(t, tx, changes)
		})
	}
	for _, slot := range []byte{0x40, 0xc0} {
		for _, kind := range []string{"nested", "nil", "occupied"} {
			t.Run(fmt.Sprintf("split=%x/%s", slot, kind), func(t *testing.T) {
				tx := withTx(t)
				tree := tx.Bucket(paths)
				var err error
				switch kind {
				case "nested":
					_, err = tree.CreateBucket([]byte{slot})
				case "nil":
					err = tree.Put([]byte{slot}, nil)
				case "occupied":
					err = tree.Put([]byte{slot}, []byte{1})
				}
				if err != nil {
					t.Fatal(err)
				}
				reject(t, tx, map[string][]byte{"c": {1}})
			})
		}
	}
}
