package assetlab

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
)

func storeFixture(t *testing.T) (string, utxo.Hash, []utxo.Output, utxo.Block) {
	t.Helper()
	network := utxo.Hash{0xa7}
	owner, key := labIdentity(71)
	n := utxo.AmountFromUint64
	var allocations []utxo.Output
	block := utxo.Block{Height: 1, Hash: utxo.Hash{0x9a}}
	for i := range 2 {
		allocations = append(allocations, utxo.Output{OwnerID: owner, ConditionType: utxo.ConditionMLDSA65, Amount: n(10)})
		raw, _ := signedOperation(t, Body{
			Network: network, Op: Issue, Recipient: owner, Quantity: n(uint64(100 + i)), Fee: n(1), Change: n(9),
			Native: utxo.Outpoint{TxID: hash("genesis", network[:]), Index: uint32(i)},
		}, key)
		block.Transactions = append(block.Transactions, raw)
	}
	return filepath.Join(t.TempDir(), "lab.db"), network, allocations, block
}

func openStoreFixture(t *testing.T, path string, network utxo.Hash, allocations []utxo.Output) *Store {
	t.Helper()
	store, err := Open(path, network, allocations)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func requireStored(t *testing.T, store *Store, want *State, block utxo.Block) {
	t.Helper()
	state, err := store.Snapshot()
	if err != nil || !reflect.DeepEqual(state, want) {
		t.Fatalf("unexpected durable snapshot: %+v, error %v, want %+v", state, err, want)
	}
	info, err := store.Info()
	if err != nil || !info.Initialized || info.Height != want.Height || info.AppHash != want.AppHash() ||
		info.LastBlockHash != block.Hash || info.TransactionCount != uint32(len(block.Transactions)) {
		t.Fatalf("unexpected durable metadata: %+v, error %v", info, err)
	}
	if block.Height != 0 {
		var raw []byte
		for _, tx := range block.Transactions {
			raw = binary.LittleEndian.AppendUint32(raw, uint32(len(tx)))
			raw = append(raw, tx...)
		}
		if info.BatchHash != hash("batch", raw) {
			t.Fatalf("incorrect ordered batch hash %x", info.BatchHash)
		}
	}
}

func requireRejectedOpen(t *testing.T, path string, network utxo.Hash, allocations []utxo.Output) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path, network, allocations); err == nil {
		s.Close()
		t.Fatal("accepted incompatible store")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("rejected open changed database: %v", err)
	}
}

func TestStoreRejectsForeignFiles(t *testing.T) {
	path, network, allocations, _ := storeFixture(t)
	empty := filepath.Join(t.TempDir(), "empty.db")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	requireRejectedOpen(t, empty, network, allocations)
	g := utxo.Genesis{NetworkID: network, Allocations: allocations}
	ledger, err := utxo.Open(path, g)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.InitChain(g); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	requireRejectedOpen(t, path, network, allocations)
}

func TestStoreInitialization(t *testing.T) {
	path, network, allocations, block := storeFixture(t)
	other := slices.Clone(allocations)
	// Keep the supply unchanged so the check must bind the allocations themselves.
	other[0].OwnerID = utxo.Hash{99}
	foreign := utxo.Hash{55}
	expected, err := New(network, allocations)
	if err != nil {
		t.Fatal(err)
	}
	store := openStoreFixture(t, path, network, allocations)
	rejectMismatch := func() {
		t.Helper()
		if _, err := store.InitChain(foreign, allocations); err == nil {
			t.Fatal("accepted another network")
		}
		if _, err := store.InitChain(network, other); err == nil {
			t.Fatal("accepted another genesis")
		}
	}
	rejectMismatch()
	if _, err := store.Finalize(block); err == nil {
		t.Fatal("finalized before initialization")
	}
	if err := store.Commit(); err == nil {
		t.Fatal("committed before initialization")
	}
	if _, err := store.Snapshot(); err == nil {
		t.Fatal("exposed an uninitialized snapshot")
	}
	if info, err := store.Info(); err != nil || info.Initialized || info.Height != 0 || info.AppHash != (utxo.Hash{}) {
		t.Fatalf("uninitialized metadata: %+v, error %v", info, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	requireRejectedOpen(t, path, foreign, allocations)
	requireRejectedOpen(t, path, network, other)
	for i := range 2 {
		store = openStoreFixture(t, path, network, allocations)
		if i == 1 {
			requireStored(t, store, expected, utxo.Block{})
		}
		for range 2 {
			if got, err := store.InitChain(network, allocations); err != nil || got != expected.AppHash() {
				t.Fatalf("initial hash %x, error %v", got, err)
			}
		}
		rejectMismatch()
		requireStored(t, store, expected, utxo.Block{})
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		requireRejectedOpen(t, path, foreign, allocations)
		requireRejectedOpen(t, path, network, other)
	}
}

func TestStoreFinalizeCommitReplay(t *testing.T) {
	path, network, allocations, block := storeFixture(t)
	expected, err := New(network, allocations)
	if err != nil {
		t.Fatal(err)
	}
	store := openStoreFixture(t, path, network, allocations)
	if _, err := store.InitChain(network, allocations); err != nil {
		t.Fatal(err)
	}
	reversed := block
	reversed.Transactions = [][]byte{block.Transactions[1], block.Transactions[0]}
	wrongHash := block
	wrongHash.Hash[0]++
	invalid := block
	invalid.Transactions = [][]byte{block.Transactions[0], block.Transactions[0]}
	reject := func(bad ...utxo.Block) {
		t.Helper()
		for _, candidate := range bad {
			if _, err := store.Finalize(candidate); err == nil {
				t.Fatalf("accepted conflicting block at height %d with hash %x", candidate.Height, candidate.Hash)
			}
		}
	}
	reject(utxo.Block{}, utxo.Block{Height: 2}, invalid,
		utxo.Block{Height: 1, Transactions: make([][]byte, utxo.MaxBlockInputs+1)},
		utxo.Block{Height: 1, Transactions: [][]byte{make([]byte, utxo.MaxBlockTxBytes+1)}})
	requireStored(t, store, expected, utxo.Block{})
	result, err := store.Finalize(block)
	if err != nil {
		t.Fatal(err)
	}
	reject(wrongHash, reversed, utxo.Block{Height: 2})
	if _, err := store.InitChain(network, allocations); err == nil {
		t.Fatal("accepted InitChain with a pending block")
	}
	if duplicate, err := store.Finalize(block); err != nil || duplicate != result {
		t.Fatalf("pending replay result %+v, error %v", duplicate, err)
	}
	requireStored(t, store, expected, utxo.Block{})
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = openStoreFixture(t, path, network, allocations)
	requireStored(t, store, expected, utxo.Block{})
	if duplicate, err := store.Finalize(block); err != nil || duplicate != result {
		t.Fatalf("restaged result %+v, error %v", duplicate, err)
	}
	if err := expected.ApplyBlock(1, block.Transactions); err != nil {
		t.Fatal(err)
	}
	if result.AppHash != expected.AppHash() || result.TransactionCount != 2 {
		t.Fatalf("incorrect finalized result %+v", result)
	}
	for range 2 {
		if err := store.Commit(); err != nil {
			t.Fatal(err)
		}
		requireStored(t, store, expected, block)
	}
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	clear(snapshot.Assets)
	clear(snapshot.Outputs)
	snapshot.Burned = utxo.MaxAmount()
	requireStored(t, store, expected, block)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store = openStoreFixture(t, path, network, allocations)
	requireStored(t, store, expected, block)
	if _, err := store.InitChain(network, allocations); err == nil {
		t.Fatal("reset initialized chain at positive height")
	}
	reject(wrongHash, reversed, utxo.Block{Height: 3})
	replay, err := store.Finalize(block)
	if err != nil || replay != result {
		t.Fatalf("replay result %+v, error %v, want %+v", replay, err, result)
	}
	if err := store.Commit(); err != nil {
		t.Fatal(err)
	}
	requireStored(t, store, expected, block)
	empty := utxo.Block{Height: 2, Hash: utxo.Hash{3}}
	next, err := store.Finalize(empty)
	if err != nil {
		t.Fatal(err)
	}
	requireStored(t, store, expected, block)
	if err := expected.ApplyBlock(2, nil); err != nil {
		t.Fatal(err)
	}
	if next.TransactionCount != 0 || next.AppHash != expected.AppHash() {
		t.Fatalf("incorrect empty block result %+v", next)
	}
	if err := store.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = openStoreFixture(t, path, network, allocations)
	defer store.Close()
	reject(block)
	requireStored(t, store, expected, empty)
}
