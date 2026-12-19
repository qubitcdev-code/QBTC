package qtree

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func layoutDatabase(t testing.TB, path string, page int, initPaths bool) *bolt.DB {
	t.Helper()
	db, err := bolt.Open(path, 0600, &bolt.Options{PageSize: page})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if db.Info().PageSize != page || db.NoSync || db.NoGrowSync || db.NoFreelistSync {
		t.Fatal("unexpected page size or synchronization settings")
	}
	if initPaths {
		if err := db.Update(InitPaths); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// Check the entire raw model as well as the canonical tree and detached
// proofs, including absence and the distinction between nil and empty.
func layoutProofs(t *testing.T, db *bolt.DB, root digest, keys []string, model map[string][]byte) [][]byte {
	t.Helper()
	var proofs [][]byte
	err := db.View(func(tx *bolt.Tx) error {
		got, err := Root(tx)
		if err != nil || got != root {
			return fmt.Errorf("stored root %x, want %x: %v", got, root, err)
		}
		got, err = Audit(tx)
		if err != nil || got != root {
			return fmt.Errorf("audited root %x, want %x: %v", got, root, err)
		}
		seen := 0
		err = Walk(tx, func(k, v []byte) error {
			if want, ok := model[string(k)]; !ok || v == nil || !bytes.Equal(v, want) {
				return fmt.Errorf("unexpected record %x", k)
			}
			seen++
			return nil
		})
		if err != nil || seen != len(model) {
			return fmt.Errorf("walked %d records, want %d: %v", seen, len(model), err)
		}
		for _, key := range keys {
			k, want := []byte(key), model[key]
			v, err := Get(tx, k)
			if err != nil || (v == nil) != (want == nil) || !bytes.Equal(v, want) {
				return fmt.Errorf("read %x for %x, want %x: %v", v, k, want, err)
			}
			v, proof, err := Prove(tx, k)
			if err != nil || (v == nil) != (want == nil) || !bytes.Equal(v, want) {
				return fmt.Errorf("proof value %x for %x, want %x: %v", v, k, want, err)
			}
			if err := Verify(root, k, want, proof); err != nil {
				return fmt.Errorf("verify %x: %w", k, err)
			}
			proofs = append(proofs, proof)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return proofs
}

func TestLayoutInteroperability(t *testing.T) {
	keys := []string{"a", "b", "c", "d"}
	for i := range 28 {
		keys = append(keys, string([]byte{0, byte(i), 0xff}))
	}
	// Split above the compressed branch for a and b, then promote it again.
	edits := []map[string][]byte{
		{"a": {}}, {"b": []byte("v")}, {"c": []byte("123")}, {"d": []byte("0")},
		{"c": nil, "d": nil}, {"a": {}, "b": nil}, {"a": nil},
	}
	r := rand.New(rand.NewSource(219))
	for round := range 24 {
		batch := map[string][]byte{}
		for _, i := range r.Perm(len(keys))[:14] {
			batch[keys[i]] = [][]byte{nil, nil, {}, {byte(round), byte(i)}}[r.Intn(4)]
		}
		edits = append(edits, batch)
	}
	clearAll := map[string][]byte{}
	for _, k := range keys {
		clearAll[k] = nil
	}
	edits = append(edits, clearAll)

	for _, page := range []int{4096, 16384} {
		t.Run(fmt.Sprintf("page=%d", page), func(t *testing.T) {
			dir := t.TempDir()
			dbs := []*bolt.DB{
				layoutDatabase(t, filepath.Join(dir, "digest.db"), page, false),
				layoutDatabase(t, filepath.Join(dir, "paths.db"), page, true),
			}
			model := map[string][]byte{}
			root := empty
			check := func() [][]byte {
				t.Helper()
				a := layoutProofs(t, dbs[0], root, keys, model)
				b := layoutProofs(t, dbs[1], root, keys, model)
				if !reflect.DeepEqual(a, b) {
					t.Fatal("different proof bytes across layouts")
				}
				return a
			}
			reopen := func() {
				t.Helper()
				for i, db := range dbs {
					path := db.Path()
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
					dbs[i] = layoutDatabase(t, path, page, false)
				}
			}
			previous := check()
			abort := errors.New("cancel staged batch")
			for i, batch := range edits {
				var predicted digest
				for j, db := range dbs {
					err := db.View(func(tx *bolt.Tx) error {
						got, err := Preview(tx, batch)
						if err != nil {
							return err
						}
						if j > 0 && predicted != got {
							return fmt.Errorf("different preview roots at step %d", i)
						}
						predicted = got
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					err = db.Update(func(tx *bolt.Tx) error {
						got, err := Apply(tx, batch)
						if err != nil || got != predicted {
							return fmt.Errorf("staged root %x, want %x: %v", got, predicted, err)
						}
						return abort
					})
					if !errors.Is(err, abort) {
						t.Fatal("rollback failed", err)
					}
				}
				if !reflect.DeepEqual(previous, check()) {
					t.Fatalf("rollback changed proofs at step %d", i)
				}
				for _, db := range dbs {
					if got := apply(t, db, batch, false); got != predicted {
						t.Fatalf("commit changed predicted root at step %d", i)
					}
				}
				for k, v := range batch {
					if v == nil {
						delete(model, k)
					} else {
						model[k] = v
					}
				}
				root = predicted
				if i == 3 && fmt.Sprintf("%x", root) != "e206e285f815a4cfadd6ed99013f7413ed9317a2969d49beca201f216be0b575" {
					t.Fatal("four-record commitment changed")
				}
				previous = check()
				if i == 4 || i == 16 || i == len(edits)-1 {
					reopen()
					if !reflect.DeepEqual(previous, check()) {
						t.Fatalf("reopen changed proofs at step %d", i)
					}
				}
			}
			if root != empty {
				t.Fatal("tree not empty after deleting every key")
			}
		})
	}
}

const (
	layoutLanes = 1024
	layoutBatch = 64
)

// Generate record shapes only. There are no signatures, ABCI calls,
// journal entries or consensus messages in these measurements.
func layoutKey(kind byte, index int) string {
	id := sha256.Sum256(binary.LittleEndian.AppendUint64(nil, uint64(index)))
	k := append([]byte{kind}, id[:]...)
	if kind == 'C' {
		k = append(k, 0, 0, 0, 0)
	}
	return string(k)
}

func layoutCoins(start, count int, spend bool) map[string][]byte {
	header := make([]byte, 420)
	binary.LittleEndian.PutUint64(header[32:], uint64(start+count))
	changes := map[string][]byte{"H": header}
	for i := start; i < start+count; i++ {
		if spend {
			changes[layoutKey('C', i-layoutLanes)] = nil
		}
		changes[layoutKey('I', i)] = []byte{1}
		coin := make([]byte, 57)
		coin[0], coin[16], coin[17], coin[49] = 1, 1, byte(i%4), 1
		changes[layoutKey('C', i)] = coin
	}
	return changes
}

func benchmarkLayout(b *testing.B, page, ids int, paths bool) {
	db := layoutDatabase(b, filepath.Join(b.TempDir(), "tree.db"), page, paths)
	for start := 0; start < ids-layoutLanes; start += 4096 {
		batch := map[string][]byte{}
		for i := start; i < min(start+4096, ids-layoutLanes); i++ {
			batch[layoutKey('I', i)] = []byte{1}
		}
		apply(b, db, batch, false)
	}
	apply(b, db, layoutCoins(ids-layoutLanes, layoutLanes, false), true)

	b.ReportAllocs()
	before := db.Stats().TxStats
	next := ids
	var root digest
	for b.Loop() {
		b.StopTimer()
		changes := layoutCoins(next, layoutBatch, true)
		next += layoutBatch
		b.StartTimer()
		err := db.Update(func(tx *bolt.Tx) error {
			var err error
			root, err = Apply(tx, changes)
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	after := db.Stats().TxStats
	n := float64(next - ids)
	b.ReportMetric(float64(after.GetPageAlloc()-before.GetPageAlloc())/n, "page-B/transfer")
	b.ReportMetric(float64(after.GetWrite()-before.GetWrite())/n, "writes/transfer")
	b.ReportMetric(float64(after.GetSpill()-before.GetSpill())/n, "spills/transfer")
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/n, "ns/transfer")
	if err := db.View(func(tx *bolt.Tx) error {
		got, err := Audit(tx)
		if err != nil || got != root {
			return fmt.Errorf("final audit %x, want %x: %v", got, root, err)
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
}

// Use a fixed count such as -benchtime=32x so both layouts receive the
// same growing sequence. One operation commits 64 transfer-shaped edits.
func BenchmarkLayoutWrites(b *testing.B) {
	for _, page := range []int{4096, 16384} {
		for _, ids := range []int{1024, 33000, 198000} {
			for _, layout := range []string{"digest", "paths"} {
				b.Run(fmt.Sprintf("page=%d/ids=%d/%s", page, ids, layout), func(b *testing.B) {
					benchmarkLayout(b, page, ids, layout == "paths")
				})
			}
		}
	}
}
