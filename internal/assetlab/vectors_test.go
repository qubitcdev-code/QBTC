package assetlab

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestQIP144ReviewedVectors(t *testing.T) {
	raw, err := os.ReadFile("../../docs/protocol/testdata/asset-v1/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Network      string            `json:"network_id"`
		Genesis      string            `json:"genesis_tx_id"`
		Asset        string            `json:"asset_id"`
		Owners       map[string]string `json:"owners"`
		Transactions []struct {
			Operation string      `json:"operation"`
			Sender    string      `json:"sender_id"`
			Recipient string      `json:"recipient_id"`
			Quantity  utxo.Amount `json:"quantity"`
			Fee       utxo.Amount `json:"fee"`
			Change    utxo.Amount `json:"native_change"`
			Body      string      `json:"body_hex"`
			ID        string      `json:"tx_id"`
			Digest    string      `json:"signing_digest"`
			Signature string      `json:"signature_sha256"`
			Transport string      `json:"transport_hash"`
		} `json:"transactions"`
		States []struct {
			Height  uint64      `json:"height"`
			Burned  utxo.Amount `json:"burned"`
			Supply  utxo.Amount `json:"supply"`
			Hash    string      `json:"state_hash"`
			Outputs []struct {
				TxID   string      `json:"tx_id"`
				Index  uint32      `json:"index"`
				Asset  string      `json:"asset_id"`
				Owner  string      `json:"owner_id"`
				Amount utxo.Amount `json:"amount"`
			} `json:"utxos"`
		} `json:"states"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.Transactions) != 3 || len(vectors.States) != 4 {
		t.Fatal("expected three operations and four state checkpoints")
	}
	id := func(value string) utxo.Hash {
		t.Helper()
		data, err := hex.DecodeString(value)
		if err != nil || len(data) != 32 {
			t.Fatalf("invalid fixture hash %q", value)
		}
		return utxo.Hash(data)
	}
	network, genesis, asset := id(vectors.Network), id(vectors.Genesis), id(vectors.Asset)
	a, b := id(vectors.Owners["A"]), id(vectors.Owners["B"])
	units := utxo.AmountFromUint64
	fresh := func() *State {
		t.Helper()
		state, err := New(network, []utxo.Output{
			{OwnerID: a, Amount: units(100), ConditionType: utxo.ConditionMLDSA65},
			{OwnerID: b, Amount: units(100), ConditionType: utxo.ConditionMLDSA65},
		})
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	check := func(state *State, height int) {
		t.Helper()
		want := vectors.States[height]
		if want.Height != uint64(height) || state.Height != want.Height || state.Burned != want.Burned || state.AppHash() != id(want.Hash) {
			t.Fatalf("checkpoint %d: height %d, burned %s, AppHash %x", height, state.Height, state.Burned, state.AppHash())
		}
		registry := make(map[utxo.Hash]utxo.Amount)
		if height != 0 {
			registry[asset] = want.Supply
		}
		outputs := make(map[utxo.Outpoint]Output)
		for _, entry := range want.Outputs {
			point := utxo.Outpoint{TxID: id(entry.TxID), Index: entry.Index}
			outputs[point] = Output{Asset: id(entry.Asset), Owner: id(entry.Owner), Amount: entry.Amount}
		}
		if len(outputs) != len(want.Outputs) || !maps.Equal(state.Outputs, outputs) || !maps.Equal(state.Assets, registry) {
			t.Fatalf("checkpoint %d: unexpected registry or live outputs: %+v %+v", height, state.Assets, state.Outputs)
		}
	}

	state := fresh()
	check(state, 0)
	issueID := id(vectors.Transactions[0].ID)
	sendID := id(vectors.Transactions[1].ID)
	bodies := []Body{
		{Network: network, Op: Issue, Recipient: a, Quantity: units(1000), Fee: units(10), Change: units(90),
			Native: utxo.Outpoint{TxID: genesis}},
		{Network: network, Op: Transfer, Asset: asset, Recipient: b, Quantity: units(250), Fee: units(2), Change: units(88),
			Native: utxo.Outpoint{TxID: issueID}, Tokens: []utxo.Outpoint{{TxID: issueID, Index: 1}}},
		{Network: network, Op: Transfer, Asset: asset, Recipient: a, Quantity: units(1), Fee: units(1), Change: units(99),
			Native: utxo.Outpoint{TxID: genesis, Index: 1}, Tokens: []utxo.Outpoint{{TxID: sendID, Index: 1}}},
	}
	var batch [][]byte
	for i, body := range bodies {
		want := vectors.Transactions[i]
		seed := []byte{1, 1, 2}[i]
		pub, key := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{seed})
		wire, err := Sign(body, key)
		if err != nil {
			t.Fatalf("sign transaction %d: %v", i, err)
		}
		bodySize := 186 + 36*len(body.Tokens)
		if len(wire) != bodySize+mldsa65.PublicKeySize+mldsa65.SignatureSize || hex.EncodeToString(wire[:bodySize]) != want.Body {
			t.Fatalf("transaction %d: incorrect wire size or body bytes", i)
		}
		var packed [mldsa65.PublicKeySize]byte
		pub.Pack(&packed)
		signature := wire[bodySize+len(packed):]
		digest := sha256.Sum256(append([]byte("QBTC/LAB/sign/1\x00"), wire[:bodySize]...))
		if !bytes.Equal(wire[bodySize:bodySize+len(packed)], packed[:]) || digest != id(want.Digest) ||
			sha256.Sum256(signature) != id(want.Signature) || sha256.Sum256(wire) != id(want.Transport) ||
			!mldsa65.Verify(pub, digest[:], []byte("QBTC/LAB/1"), signature) {
			t.Fatalf("transaction %d: invalid witness, signing digest or transport hash", i)
		}
		tx, err := Decode(wire)
		if err != nil {
			t.Fatalf("decode transaction %d: %v", i, err)
		}
		if tx.ID != id(want.ID) || tx.Owner != id(want.Sender) || tx.Recipient != id(want.Recipient) ||
			tx.Network != network || tx.Op != body.Op || want.Operation != []string{"issue", "transfer", "transfer"}[i] ||
			tx.Asset != body.Asset || (i == 0 && tx.IssuedID != asset) || tx.Quantity != want.Quantity ||
			tx.Fee != want.Fee || tx.Change != want.Change || tx.Native != body.Native || !slices.Equal(tx.Tokens, body.Tokens) {
			t.Fatalf("transaction %d: decoded fields disagree with reviewed vector", i)
		}
		if err := state.ApplyBlock(uint64(i+1), [][]byte{wire}); err != nil {
			t.Fatalf("apply transaction %d: %v", i, err)
		}
		check(state, i+1)
		batch = append(batch, wire)
	}

	// Both transfers consume outputs produced earlier in this same block.
	// The final vector's state encoding now commits to height one instead of three.
	single := fresh()
	if err := single.ApplyBlock(1, batch); err != nil {
		t.Fatal(err)
	}
	if single.Height != 1 || single.Burned != state.Burned || !maps.Equal(single.Assets, state.Assets) ||
		!maps.Equal(single.Outputs, state.Outputs) || single.AppHash() != id("e721ef4baf036fcd1a19d7c6cefa27f0994975f6f73b2331f8a23ab9fd837e9f") {
		t.Fatalf("same-block spend mismatch at height %d, burned %s, AppHash %x", single.Height, single.Burned, single.AppHash())
	}
}
