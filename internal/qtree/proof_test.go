package qtree

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestProofPaths(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "tree"))
	read := func(key string, root digest, want []byte) []byte {
		t.Helper()
		var value, proof []byte
		if err := db.View(func(tx *bolt.Tx) error {
			var err error
			value, proof, err = Prove(tx, []byte(key))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if (want == nil) != (value == nil) || !bytes.Equal(value, want) || Verify(root, []byte(key), value, proof) != nil {
			t.Fatalf("bad proof for %q: %x", key, proof)
		}
		return proof
	}
	if proof := read("a", empty, nil); len(proof) != 0 || Verify(empty, []byte("a"), []byte{}, proof) == nil || Verify(empty, []byte("a"), nil, []byte{0}) == nil {
		t.Fatal("empty root proof")
	}
	root := apply(t, db, map[string][]byte{"a": {}}, true)
	single := read("a", root, []byte{})
	if fmt.Sprintf("%x", sha256.Sum256(single)) != "a155eee361de00d5cd9da399cda5130980b032d0e31e47682ea81127a15e180e" ||
		Verify(root, []byte("a"), nil, single) == nil {
		t.Fatal("empty value vector")
	}
	read("b", root, nil)
	root = apply(t, db, map[string][]byte{"b": []byte("v")}, true)
	// K(a) and K(b) start with zero. K(c) starts with one and
	// immediately diverges from the compressed branch prefix.
	if proof := read("c", root, nil); len(proof) != branchSize {
		t.Fatal("expected divergent branch")
	}
	member := read("b", root, []byte("v"))
	if len(member) != branchSize+leafSize || Verify(root, []byte("a"), []byte("v"), member) == nil ||
		Verify(root, []byte("b"), []byte("w"), member) == nil || Verify(root, []byte("b"), nil, member) == nil ||
		Verify(root, []byte("b"), []byte("v"), append(bytes.Clone(member), 0)) == nil ||
		Verify(root, nil, nil, member) == nil {
		t.Fatal("invalid membership accepted")
	}
	for i := range member {
		mutant := bytes.Clone(member)
		mutant[i] ^= 1
		if Verify(root, []byte("b"), []byte("v"), mutant) == nil || Verify(root, []byte("b"), []byte("v"), member[:i]) == nil {
			t.Fatalf("accepted altered proof at %d", i)
		}
	}
	updated := apply(t, db, map[string][]byte{"b": nil}, true)
	read("b", updated, nil)
	if Verify(updated, []byte("b"), []byte("v"), member) == nil || Verify(root, []byte("b"), []byte("v"), member) != nil {
		t.Fatal("proof not bound to the original snapshot")
	}
	tx, err := db.Begin(true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := tx.Bucket(records).Put([]byte("a"), []byte("replaced")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Prove(tx, []byte("a")); err == nil {
		t.Fatal("accepted inconsistent record")
	}
}

func TestProofDepthAndEdges(t *testing.T) {
	key, value := []byte("edge"), []byte("v")
	path := hash('K', key)
	id := func(n node) digest {
		raw := n.encode()
		return hash(raw[0], raw[1:])
	}
	parent := func(depth int, child digest) node {
		n := node{depth: depth, path: prefix(path, depth)}
		side := bit(path, depth)
		n.child[side] = child
		n.child[1-side] = hash('S', []byte{byte(depth)})
		return n
	}
	n := leaf(path, value)
	proof := n.encode()
	for i := 255; i >= 0; i-- {
		n = parent(i, id(n))
		proof = append(n.encode(), proof...)
	}
	if len(proof) != maxProofBytes || Verify(id(n), key, value, proof) != nil ||
		Verify(id(n), key, value, append(proof, 0)) == nil {
		t.Fatal("deepest possible proof")
	}

	// Rehash malformed synthetic nodes so digest checks alone would pass.
	wrong := path
	wrong[0] ^= 0x80
	for _, child := range []node{leaf(wrong, value), parent(0, id(leaf(path, value)))} {
		p := parent(0, id(child))
		if Verify(id(p), key, nil, append(p.encode(), child.encode()...)) == nil {
			t.Fatal("accepted malformed edge")
		}
	}
}
