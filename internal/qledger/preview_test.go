package qledger

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestTransferPreview(t *testing.T) {
	f := makeWallet(t)
	s, _ := f.app.Store().Tip()
	network := s.NetworkID()
	raw := f.current.Txs[0]
	points, err := TransferInputs(network, raw)
	appMust(t, err)
	if !slices.Equal(points, f.points[:1]) {
		t.Fatal("wrong request")
	}
	before, err := f.light.VerifyCoins(f.points, f.before, f.signed(t, f.current, types.BlockIDFlagCommit))
	appMust(t, err)
	coins := before[:1]
	id, fee, err := PreviewTransfer(network, f.before.Height+1, raw, coins)
	appMust(t, err)
	if id != f.points[1].TxID || fee != utxo.AmountFromUint64(8) {
		t.Fatal("wrong body ID or fee")
	}

	badSig := bytes.Clone(raw)
	badSig[len(badSig)-1] ^= 1
	if _, err := TransferInputs(network, badSig); err != nil {
		t.Fatal("structure check depends on witness verification")
	}
	wrongCoin := *coins[0]
	wrongCoin.Value = utxo.AmountFromUint64(99)
	locked := *coins[0]
	locked.First = 3
	for _, tc := range []struct {
		network utxo.Hash
		height  int64
		raw     []byte
		coins   []*Coin
	}{
		{network, 2, badSig, coins},
		{network, 2, raw, []*Coin{&wrongCoin}},
		{network, 2, raw, []*Coin{&locked}},
		{network, 2, raw, nil},
		{network, 2, raw, []*Coin{nil}},
		{network, 2, raw, before},
		{network, 0, raw, coins},
		{utxo.Hash{}, 2, raw, coins},
		{network, 2, raw[4:], coins},
	} {
		id, fee, err := PreviewTransfer(tc.network, tc.height, tc.raw, tc.coins)
		if err == nil || id != (utxo.Hash{}) || !fee.IsZero() {
			t.Fatal("invalid preview returned a result")
		}
	}
}

func TestTransferPreviewPositions(t *testing.T) {
	// Both inputs use the same key. Even swapping the coin and witness
	// together must fail because the digest also commits to the position.
	pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{9})
	var packed [mldsa65.PublicKeySize]byte
	pk.Pack(&packed)
	owner := utxo.OwnerID(packed)
	units := utxo.AmountFromUint64
	coins := []*Coin{
		{Value: units(7), Owner: owner, First: 1},
		{Value: units(5), Owner: owner, First: 2},
	}
	tx := utxo.Transaction{
		Body: utxo.Body{
			NetworkID: utxo.Hash{1},
			Inputs:    []utxo.Outpoint{{TxID: utxo.Hash{2}, Index: 1}, {TxID: utxo.Hash{2}}},
			Outputs:   []utxo.Output{{Amount: units(10), ConditionType: utxo.ConditionMLDSA65, OwnerID: owner}},
		},
		Witnesses: make([]utxo.Witness, len(coins)),
	}
	body, err := utxo.EncodeBody(tx.Body)
	appMust(t, err)
	body = append([]byte(magic), body...)
	for i, c := range coins {
		d := spendDigest(body, uint32(i), *c)
		tx.Witnesses[i].PublicKey = packed
		appMust(t, mldsa65.SignTo(sk, d[:], []byte(spendContext), false, tx.Witnesses[i].Signature[:]))
	}
	encode := func() []byte {
		wire, err := utxo.EncodeTransaction(tx)
		appMust(t, err)
		return append([]byte(magic), wire...)
	}
	raw := encode()
	id, fee, err := PreviewTransfer(tx.NetworkID, 2, raw, coins)
	appMust(t, err)
	if id != digest("tx", body) || fee != units(2) {
		t.Fatal("wrong multi-input body ID or fee")
	}
	reject := func(wire []byte, inputs []*Coin) {
		t.Helper()
		id, fee, err := PreviewTransfer(tx.NetworkID, 2, wire, inputs)
		if !errors.Is(err, utxo.ErrAuthorization) || id != (utxo.Hash{}) || !fee.IsZero() {
			t.Fatalf("unexpected reordered preview: %x, %s, %v", id, fee, err)
		}
	}
	swapped := []*Coin{coins[1], coins[0]}
	reject(raw, swapped)
	slices.Reverse(tx.Witnesses)
	reordered := encode()
	reject(reordered, coins)
	reject(reordered, swapped)
}

func TestTransferInputOrder(t *testing.T) {
	network := utxo.Hash{1}
	tx := utxo.Transaction{
		Body: utxo.Body{NetworkID: network,
			Inputs:  []utxo.Outpoint{{Index: 4}, {Index: 2}},
			Outputs: []utxo.Output{{Amount: utxo.AmountFromUint64(1), ConditionType: utxo.ConditionMLDSA65}},
		}, Witnesses: make([]utxo.Witness, 2),
	}
	encode := func() []byte {
		raw, err := utxo.EncodeTransaction(tx)
		appMust(t, err)
		return append([]byte(magic), raw...)
	}
	raw := encode()
	points, err := TransferInputs(network, raw)
	appMust(t, err)
	if !slices.Equal(points, tx.Inputs) {
		t.Fatal("input order changed")
	}
	if _, err := TransferInputs(utxo.Hash{}, raw); err == nil {
		t.Fatal("accepted foreign transaction")
	}
	tx.Inputs[0] = tx.Inputs[1]
	duplicate := encode()
	tx.Inputs[0].Index = 4
	tx.Outputs[0].Amount = utxo.Amount{}
	for _, bad := range [][]byte{nil, raw[4:], []byte("QRC2"), append(raw, 1), duplicate, encode()} {
		if _, err := TransferInputs(network, bad); err == nil {
			t.Fatal("accepted invalid transfer")
		}
	}
}
