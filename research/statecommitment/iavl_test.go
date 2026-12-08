package statecommitment

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"

	"github.com/cosmos/iavl"
	iavldb "github.com/cosmos/iavl/db"
	ics23 "github.com/cosmos/ics23/go"
)

func TestVersionedProofs(t *testing.T) {
	for _, count := range []int{1_000, 10_000, 100_000} {
		t.Run(fmt.Sprintf("UTXOs_%d", count), func(t *testing.T) {
			dir := t.TempDir()
			spent, created := outpointKey(0), outpointKey(uint64(count))
			value := outputValue(2)
			var originalRoot, updatedRoot []byte
			func() {
				tree, closeTree := openTree(t, dir)
				defer closeTree()
				originalRoot = seedTree(t, tree, count)
				moveOutput(t, tree, spent, created, value)
				updatedRoot = saveVersion(t, tree, 2)
			}()

			tree, closeTree := openTree(t, dir)
			defer closeTree()
			if version, err := tree.LoadVersion(0); err != nil || version != 2 || !bytes.Equal(tree.Hash(), updatedRoot) {
				t.Fatalf("reopen returned version %d and root %x, error %v", version, tree.Hash(), err)
			}
			oldProof := serializedProof(t, tree, spent, 1)
			present := serializedProof(t, tree, created, 2)
			absent := serializedProof(t, tree, spent, 2)
			if !ics23.VerifyMembership(ics23.IavlSpec, originalRoot, oldProof, spent, value) ||
				!ics23.VerifyMembership(ics23.IavlSpec, updatedRoot, present, created, value) ||
				!ics23.VerifyNonMembership(ics23.IavlSpec, updatedRoot, absent, spent) {
				t.Fatal("a versioned proof failed verification")
			}
			if ics23.VerifyMembership(ics23.IavlSpec, updatedRoot, oldProof, spent, value) ||
				ics23.VerifyMembership(ics23.IavlSpec, updatedRoot, present, created, outputValue(3)) ||
				ics23.VerifyMembership(ics23.IavlSpec, updatedRoot, present, spent, value) ||
				ics23.VerifyNonMembership(ics23.IavlSpec, originalRoot, absent, spent) ||
				ics23.VerifyNonMembership(ics23.IavlSpec, updatedRoot, absent, created) {
				t.Fatal("a versioned proof accepted the wrong root, key or value")
			}
			t.Logf("serialized proof sizes: membership %d bytes, non-membership %d bytes", present.Size(), absent.Size())
		})
	}
}

func TestReplayRoots(t *testing.T) {
	replay := func(dir string) [][]byte {
		tree, closeTree := openTree(t, dir)
		defer closeTree()
		roots := [][]byte{seedTree(t, tree, 1_000)}
		input := outpointKey(0)
		value := outputValue(2)
		for index := range 4 {
			next := outpointKey(uint64(1_000 + index))
			moveOutput(t, tree, input, next, value)
			roots = append(roots, saveVersion(t, tree, int64(index+2)))
			input = next
		}
		return roots
	}
	if first, second := replay(t.TempDir()), replay(t.TempDir()); !slices.EqualFunc(first, second, bytes.Equal) {
		t.Fatal("independent ordered replays produced different roots")
	}
}

func BenchmarkIAVLUpdate(b *testing.B) {
	for _, count := range []int{1_000, 10_000, 100_000} {
		b.Run(fmt.Sprintf("UTXOs_%d", count), func(b *testing.B) {
			tree, closeTree := openTree(b, b.TempDir())
			b.Cleanup(closeTree)
			seedTree(b, tree, count)
			input, value := outpointKey(0), outputValue(2)
			nextIndex, version := uint64(count), int64(2)
			b.ReportAllocs()
			for b.Loop() {
				next := outpointKey(nextIndex)
				moveOutput(b, tree, input, next, value)
				saveVersion(b, tree, version)
				input = next
				nextIndex++
				version++
			}
		})
	}
}

func openTree(t testing.TB, dir string) (*iavl.MutableTree, func()) {
	t.Helper()
	db, err := iavldb.NewGoLevelDB("state", dir)
	if err != nil {
		t.Fatal(err)
	}
	tree := iavl.NewMutableTree(db, 10_000, true, iavl.NewNopLogger(), iavl.SyncOption(true))
	return tree, func() {
		if err := tree.Close(); err != nil {
			t.Error(err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}
}

func seedTree(t testing.TB, tree *iavl.MutableTree, count int) []byte {
	t.Helper()
	keys := make([][]byte, count)
	for index := range keys {
		keys[index] = outpointKey(uint64(index))
	}
	slices.SortFunc(keys, bytes.Compare)
	spendable, background := outputValue(2), outputValue(1)
	input := outpointKey(0)
	for _, key := range keys {
		value := background
		if bytes.Equal(key, input) {
			value = spendable
		}
		if updated, err := tree.Set(key, value); err != nil || updated {
			t.Fatalf("seed tree: updated = %t, error %v", updated, err)
		}
	}
	return saveVersion(t, tree, 1)
}

func outpointKey(index uint64) []byte {
	var preimage [8]byte
	binary.LittleEndian.PutUint64(preimage[:], index)
	txID := sha256.Sum256(preimage[:])
	key := make([]byte, 1+len(txID)+4)
	key[0] = 1 // UTXO namespace.
	copy(key[1:], txID[:])
	return key
}

func outputValue(amount uint64) []byte {
	value := make([]byte, 41)
	binary.LittleEndian.PutUint64(value, amount)
	value[8] = 1  // ML-DSA-65 condition type.
	value[9] = 42 // Synthetic owner identifier.
	return value
}

func moveOutput(t testing.TB, tree *iavl.MutableTree, old, next, value []byte) {
	t.Helper()
	if removed, found, err := tree.Remove(old); err != nil || !found || !bytes.Equal(removed, value) {
		t.Fatalf("remove spent output: found = %t, error %v", found, err)
	}
	if updated, err := tree.Set(next, value); err != nil || updated {
		t.Fatalf("create output: updated = %t, error %v", updated, err)
	}
}

func saveVersion(t testing.TB, tree *iavl.MutableTree, want int64) []byte {
	t.Helper()
	root, version, err := tree.SaveVersion()
	if err != nil || version != want || len(root) != sha256.Size {
		t.Fatalf("save version %d: root %x, got version %d, error %v", want, root, version, err)
	}
	return root
}

func serializedProof(t *testing.T, tree *iavl.MutableTree, key []byte, version int64) *ics23.CommitmentProof {
	t.Helper()
	proof, err := tree.GetVersionedProof(key, version)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := proof.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var decoded ics23.CommitmentProof
	if err := decoded.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	return &decoded
}
