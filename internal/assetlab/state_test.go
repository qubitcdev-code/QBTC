package assetlab

import (
	"errors"
	"maps"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

func labIdentity(seed byte) (utxo.Hash, *mldsa65.PrivateKey) {
	pub, key := mldsa65.NewKeyFromSeed(&[32]byte{seed})
	var packed [mldsa65.PublicKeySize]byte
	pub.Pack(&packed)
	return utxo.OwnerID(packed), key
}

func signedOperation(t *testing.T, b Body, key *mldsa65.PrivateKey) ([]byte, Transaction) {
	t.Helper()
	raw, err := Sign(b, key)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	return raw, tx
}

func rejectBlock(t *testing.T, s *State, h uint64, raw ...[]byte) {
	t.Helper()
	before := s.AppHash()
	assets, outputs := maps.Clone(s.Assets), maps.Clone(s.Outputs)
	if err := s.ApplyBlock(h, raw); err == nil {
		t.Fatal("accepted invalid block")
	}
	if s.AppHash() != before || !maps.Equal(assets, s.Assets) || !maps.Equal(outputs, s.Outputs) {
		t.Fatal("rejection changed state")
	}
}

func TestAtomicAssetTransitions(t *testing.T) {
	n := utxo.AmountFromUint64
	a, ka := labIdentity(21)
	b, kb := labIdentity(22)
	network := utxo.Hash{8}
	coin := utxo.Output{OwnerID: a, ConditionType: utxo.ConditionMLDSA65, Amount: n(10)}
	other := coin
	other.OwnerID = b
	s, err := New(network, []utxo.Output{coin, coin, other})
	if err != nil {
		t.Fatal(err)
	}
	genesis := hash("genesis", network[:])
	issue := Body{Op: Issue, Network: network, Recipient: a, Quantity: utxo.MaxAmount(), Fee: n(1), Change: n(9), Native: utxo.Outpoint{TxID: genesis}}
	first, one := signedOperation(t, issue, ka)
	issue.Native.Index = 1
	second, two := signedOperation(t, issue, ka)
	rejectBlock(t, s, 2, first)
	rejectBlock(t, s, 1, first, second, first)
	if err := s.ApplyBlock(1, [][]byte{first, second}); err != nil {
		t.Fatal(err)
	}
	if len(s.Assets) != 2 || s.Burned != n(2) {
		t.Fatal("independent assets or fees lost")
	}
	rejectBlock(t, s, 2, first)
	move := Body{Op: Transfer, Network: network, Asset: one.IssuedID, Recipient: b, Quantity: utxo.MaxAmount(), Fee: n(9),
		Native: utxo.Outpoint{TxID: one.ID}, Tokens: []utxo.Outpoint{{TxID: one.ID, Index: 1}}}
	for name, mutate := range map[string]func(*Body){
		"unknown asset":     func(x *Body) { x.Asset = utxo.Hash{1} },
		"wrong asset":       func(x *Body) { x.Asset = two.IssuedID },
		"mixed assets":      func(x *Body) { x.Tokens = append(x.Tokens, utxo.Outpoint{TxID: two.ID, Index: 1}) },
		"native as token":   func(x *Body) { x.Tokens = []utxo.Outpoint{{TxID: two.ID}} },
		"token as native":   func(x *Body) { x.Native = utxo.Outpoint{TxID: two.ID, Index: 1} },
		"missing input":     func(x *Body) { x.Native.Index = 99 },
		"foreign fee payer": func(x *Body) { x.Native = utxo.Outpoint{TxID: genesis, Index: 2}; x.Change = n(1) },
		"fee mismatch":      func(x *Body) { x.Change = n(1) },
		"excess fee":        func(x *Body) { x.Fee = n(10) },
		"wrong network":     func(x *Body) { x.Network[0]++ },
	} {
		t.Run(name, func(t *testing.T) {
			x := move
			mutate(&x)
			raw, _ := signedOperation(t, x, ka)
			rejectBlock(t, s, 2, raw)
		})
	}
	thief := move
	thief.Native = utxo.Outpoint{TxID: genesis, Index: 2}
	thief.Change = n(1)
	unauthorized, _ := signedOperation(t, thief, kb)
	rejectBlock(t, s, 2, unauthorized)
	raw, paid := signedOperation(t, move, ka)
	rejectBlock(t, s, 2, raw, raw)
	if err := s.ApplyBlock(2, [][]byte{raw}); err != nil {
		t.Fatal(err)
	}
	for _, i := range []uint32{0, 2} {
		if _, exists := s.Outputs[utxo.Outpoint{TxID: paid.ID, Index: i}]; exists {
			t.Fatal("unexpected zero change")
		}
	}
	if s.Burned != n(11) || s.Outputs[utxo.Outpoint{TxID: paid.ID, Index: 1}].Amount != utxo.MaxAmount() {
		t.Fatal("incorrect exact spend")
	}
	prev := s.AppHash()
	if err := s.ApplyBlock(3, nil); err != nil || s.AppHash() == prev || s.Burned != n(11) {
		t.Fatal("invalid empty block")
	}
}

func TestAssetLimits(t *testing.T) {
	for _, limit := range []budget{{size: utxo.MaxBlockTxBytes}, {inputs: utxo.MaxBlockInputs}} {
		var used budget
		if err := used.charge(limit.size, limit.inputs); err != nil {
			t.Fatal(err)
		}
		if err := used.charge(1, 1); !errors.Is(err, utxo.ErrBlockLimit) || used != limit {
			t.Fatal("budget changed on rejection")
		}
	}
	n := utxo.AmountFromUint64
	a, key := labIdentity(40)
	network := utxo.Hash{4}
	allocations := make([]utxo.Output, 129)
	txs := make([][]byte, len(allocations))
	for i := range allocations {
		allocations[i] = utxo.Output{ConditionType: utxo.ConditionMLDSA65, OwnerID: a, Amount: n(1)}
		body := Body{Op: Issue, Network: network, Recipient: a, Quantity: n(2), Fee: n(1), Native: utxo.Outpoint{TxID: hash("genesis", network[:]), Index: uint32(i)}}
		txs[i], _ = signedOperation(t, body, key)
	}
	s, err := New(network, allocations)
	if err != nil {
		t.Fatal(err)
	}
	rejectBlock(t, s, 1, txs...)
	if err := s.ApplyBlock(1, txs[:128]); err != nil {
		t.Fatal(err)
	}
	if len(s.Assets) != 128 || s.Burned != n(128) {
		t.Fatal("missing issuance")
	}
	tx, _ := Decode(txs[0])
	excess := Body{Op: Transfer, Network: network, Asset: tx.IssuedID, Recipient: a, Quantity: n(3), Fee: n(1),
		Native: utxo.Outpoint{TxID: hash("genesis", network[:]), Index: 128}, Tokens: []utxo.Outpoint{{TxID: tx.ID, Index: 1}}}
	t.Run("mixed input budget", func(t *testing.T) {
		fresh, err := New(network, allocations)
		if err != nil {
			t.Fatal(err)
		}
		body := excess
		body.Quantity = n(2)
		spend, _ := signedOperation(t, body, key)
		// The transfer uses a native input and a token input.
		rejectBlock(t, fresh, 1, append(txs[:127:127], spend)...)
		if err := fresh.ApplyBlock(1, append(txs[:126:126], spend)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("live outpoint collision", func(t *testing.T) {
		fresh, err := New(network, allocations)
		if err != nil {
			t.Fatal(err)
		}
		fresh.Outputs[utxo.Outpoint{TxID: tx.ID, Index: 1}] = fresh.Outputs[excess.Native]
		delete(fresh.Outputs, excess.Native)
		if err := fresh.ApplyBlock(1, txs[:1]); !errors.Is(err, utxo.ErrOutpoint) {
			t.Fatalf("unexpected collision result: %v", err)
		}
		rejectBlock(t, fresh, 1, txs[1], txs[0])
	})
	invalid, _ := signedOperation(t, excess, key)
	rejectBlock(t, s, 2, invalid)
	allocations[0].Amount = utxo.MaxAmount()
	if _, err := New(network, allocations); err == nil {
		t.Fatal("accepted excess genesis")
	}
	s.Assets[tx.IssuedID] = n(3)
	rejectBlock(t, s, 2)
}

func TestSelfTransferAndMerge(t *testing.T) {
	n := utxo.AmountFromUint64
	owner, key := labIdentity(55)
	network := utxo.Hash{9}
	s, err := New(network, []utxo.Output{{ConditionType: utxo.ConditionMLDSA65, OwnerID: owner, Amount: n(3)}})
	if err != nil {
		t.Fatal(err)
	}
	issue, issued := signedOperation(t, Body{Op: Issue, Network: network, Recipient: owner, Quantity: n(6), Fee: n(1), Change: n(2),
		Native: utxo.Outpoint{TxID: hash("genesis", network[:])}}, key)
	split, parts := signedOperation(t, Body{Op: Transfer, Network: network, Recipient: owner, Asset: issued.IssuedID, Quantity: n(4), Fee: n(1), Change: n(1),
		Native: utxo.Outpoint{TxID: issued.ID}, Tokens: []utxo.Outpoint{{TxID: issued.ID, Index: 1}}}, key)
	merge, joined := signedOperation(t, Body{Op: Transfer, Network: network, Recipient: owner, Asset: issued.IssuedID, Quantity: n(6), Fee: n(1),
		Native: utxo.Outpoint{TxID: parts.ID}, Tokens: []utxo.Outpoint{{TxID: parts.ID, Index: 2}, {TxID: parts.ID, Index: 1}}}, key)
	rejectBlock(t, s, 1, issue, merge, split)
	if err := s.ApplyBlock(1, [][]byte{issue, split, merge}); err != nil {
		t.Fatal(err)
	}
	expected := Output{Asset: issued.IssuedID, Owner: owner, Amount: n(6)}
	if len(s.Outputs) != 1 || s.Outputs[utxo.Outpoint{TxID: joined.ID, Index: 1}] != expected || s.Burned != n(3) {
		t.Fatal("expected merged token output and no native change")
	}
}
