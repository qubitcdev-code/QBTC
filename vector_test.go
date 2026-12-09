package utxo

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPublishedTransferVector(t *testing.T) {
	data, err := os.ReadFile("testdata/transfer-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var vector map[string]string
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	check := func(name string, value []byte) {
		t.Helper()
		if actual := hex.EncodeToString(value); actual != vector[name] {
			t.Fatalf("%s mismatch", name)
		}
	}

	f := newFixture()
	aliceSeed, bobSeed := [32]byte{1}, [32]byte{2}
	check("alice_test_seed", aliceSeed[:])
	check("bob_test_seed", bobSeed[:])
	check("network_id", f.genesis.NetworkID[:])
	check("genesis_tx_id", f.input.TxID[:])
	check("alice_public_key", f.alice.packed[:])
	check("bob_public_key", f.bob.packed[:])
	aliceOwner, bobOwner := OwnerID(f.alice.packed), OwnerID(f.bob.packed)
	check("alice_owner_id", aliceOwner[:])
	check("bob_owner_id", bobOwner[:])

	raw := f.transfer(t)
	tx, err := DecodeTransaction(raw)
	if err != nil {
		t.Fatal(err)
	}
	body, err := EncodeBody(tx.Body)
	if err != nil {
		t.Fatal(err)
	}
	previous := f.genesis.Allocations[0]
	message, err := SpendMessage(tx.Body, 0, previous)
	if err != nil {
		t.Fatal(err)
	}
	check("previous_output", appendOutput(nil, previous))
	check("body", body)
	check("spend_message", message)
	if vector["spend_context"] != SpendContext {
		t.Fatal("spend context mismatch")
	}
	check("signature", tx.Witnesses[0].Signature[:])
	check("transaction", raw)
	txID, transportID, err := TransactionIDs(raw)
	if err != nil {
		t.Fatal(err)
	}
	check("tx_id", txID[:])
	check("transport_id", transportID[:])

	published, err := hex.DecodeString(vector["transaction"])
	if err != nil {
		t.Fatal(err)
	}
	l := openInitialized(t, filepath.Join(t.TempDir(), "vector.db"), f.genesis)
	before := snapshot(t, l)
	check("initial_state_hash", before.AppHash[:])
	check("initial_records", appendOutput(appendOutpoint(nil, f.input), before.UTXOs[f.input]))
	if _, err := l.CommitBlock(Block{Height: 1, Hash: Hash{1}, Transactions: [][]byte{published}}); err != nil {
		t.Fatal(err)
	}
	after := snapshot(t, l)
	check("final_state_hash", after.AppHash[:])
	var records []byte
	for i := range tx.Outputs {
		outpoint := Outpoint{TxID: txID, Index: uint32(i)}
		records = appendOutput(appendOutpoint(records, outpoint), after.UTXOs[outpoint])
	}
	check("final_records", records)
	if after.BurnedFees.String() != vector["burned_atomic_units"] {
		t.Fatal("burned fees mismatch")
	}
}

func TestRejectPublishedV1Transfer(t *testing.T) {
	raw, err := os.ReadFile("testdata/transfer-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var vector map[string]string
	if err := json.Unmarshal(raw, &vector); err != nil {
		t.Fatal(err)
	}
	legacy, err := hex.DecodeString(vector["transaction"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeTransaction(legacy); !errors.Is(err, ErrEncoding) {
		t.Fatalf("expected wire version rejection, got %v", err)
	}
}
