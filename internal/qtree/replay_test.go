package qtree

import (
	"bytes"
	"errors"
	"math/rand"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// Compare each update with the durable algorithm and its independent
// record-by-record reconstruction. Include binary keys, repeated overwrites,
// deletion of absent keys and actual empty values.
func TestReplayDifferential(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "tree"))
	r := NewReplay()
	model := make(map[string][]byte)
	rng := rand.New(rand.NewSource(251))
	check := func(changes map[string][]byte) {
		t.Helper()
		expected := apply(t, db, changes, true)
		root, err := r.Apply(changes)
		if err != nil || root != expected {
			t.Fatalf("replay root %x, want %x: %v", root, expected, err)
		}
		for k, v := range changes {
			model[k] = bytes.Clone(v)
			clear(v)
		}
		present := 0
		for k, want := range model {
			if want != nil {
				present++
			}
			for range 2 {
				got, err := r.Get([]byte(k))
				if err != nil || (got == nil) != (want == nil) || !bytes.Equal(got, want) {
					t.Fatalf("incorrect replay lookup %x: %v", k, err)
				}
				clear(got)
			}
		}
		var count int
		var visit func(*replayNode)
		visit = func(n *replayNode) {
			if n == nil {
				return
			}
			count++
			if n.dirty || n.checked != r.epoch || n.id != n.digest() {
				t.Fatal("stale replay node")
			}
			visit(n.child[0])
			visit(n.child[1])
		}
		visit(r.root)
		if count != max(0, 2*present-1) {
			t.Fatalf("wrong number of replay nodes %d for %d records", count, present)
		}
	}
	check(nil)
	for range 48 {
		changes := make(map[string][]byte)
		for range 24 {
			key := string([]byte{0, byte(rng.Intn(128)), 0xff})
			switch rng.Intn(4) {
			case 0:
				changes[key] = nil
			case 1:
				changes[key] = []byte{}
			default:
				changes[key] = []byte{1, byte(rng.Intn(256))}
			}
		}
		check(changes)
	}
	drop := make(map[string][]byte)
	for k := range model {
		drop[k] = nil
	}
	check(drop)
	check(map[string][]byte{"new": {42}})
}

func TestReplayRefusesDamagedPaths(t *testing.T) {
	fixture := func() *Replay {
		r := NewReplay()
		if _, err := r.Apply(map[string][]byte{"a": {1}, "b": {2}}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for label, damage := range map[string]func(*replayNode){
		"unbound root":     func(n *replayNode) { n.id[0] ^= 1 },
		"branch depth":     func(n *replayNode) { n.depth = 256 },
		"prefix":           func(n *replayNode) { n.path[31] ^= 1 },
		"missing child":    func(n *replayNode) { n.child[1] = nil },
		"duplicate child":  func(n *replayNode) { n.child[1] = n.child[0] },
		"child digest":     func(n *replayNode) { n.child[0].id[0] ^= 1 },
		"unused leaf slot": func(n *replayNode) { n.child[0].child[1] = n.child[1] },
		"key":              func(n *replayNode) { n.child[0].key = "other" },
		"value":            func(n *replayNode) { n.child[0].value[0] ^= 1 },
		"dirty node":       func(n *replayNode) { n.child[0].dirty = true },
	} {
		t.Run(label, func(t *testing.T) {
			for _, op := range []string{"lookup", "replace", "promote"} {
				r := fixture()
				key, sibling := r.root.child[0].key, r.root.child[1].key
				damage(r.root)
				var err error
				switch op {
				case "lookup":
					_, err = r.Get([]byte(key))
				case "replace":
					_, err = r.Apply(map[string][]byte{key: {7}})
				case "promote":
					_, err = r.Apply(map[string][]byte{sibling: nil})
				}
				if !errors.Is(err, corrupt) {
					t.Fatalf("%s accepted damage: %v", op, err)
				}
				if _, err = r.Get([]byte(sibling)); err == nil {
					t.Fatal("continued reading an invalid reconstruction")
				}
				if _, err = r.Apply(nil); err == nil {
					t.Fatal("continued editing an invalid reconstruction")
				}
			}
		})
	}
	for _, invalid := range []string{"", string(make([]byte, bolt.MaxKeySize+1))} {
		if _, err := fixture().Get([]byte(invalid)); !errors.Is(err, badKey) {
			t.Fatal("read invalid key", err)
		}
		r := fixture()
		if _, err := r.Apply(map[string][]byte{"valid": {3}, invalid: {1}}); !errors.Is(err, badKey) {
			t.Fatal("accepted invalid key in batch", err)
		}
		if _, err := r.Apply(nil); err == nil {
			t.Fatal("reused partial batch")
		}
	}
}
