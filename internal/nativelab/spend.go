package nativelab

import (
	"bytes"
	"encoding/hex"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

// Includes checks the authenticated transport hash at the reported height.
func (r *Report) Includes(index uint32, hash []byte) bool {
	return r != nil && r.ledger != nil && uint64(index) < uint64(len(r.receipts)) && r.receipts[index] == hex.EncodeToString(hash)
}

// SpendOne signs a single eligible fixture output, paying one atom in fees.
// A JSON report alone cannot authorize a spend. Replay must supply the coins.
func (r *Report) SpendOne(seed *[mldsa65.SeedSize]byte, to utxo.Hash) ([]byte, utxo.Amount, error) {
	var zero utxo.Amount
	if r == nil || r.ledger == nil || seed == nil {
		return nil, zero, errInvalid
	}
	s := r.ledger
	pub, priv := mldsa65.NewKeyFromSeed(seed)
	var witness utxo.Witness
	pub.Pack(&witness.PublicKey)
	owner := utxo.OwnerID(witness.PublicKey)
	fee := utxo.AmountFromUint64(1)
	var point utxo.Outpoint
	var selected Coin
	for p, c := range s.coins {
		if c.Owner != owner || c.First > s.height+1 || c.Value.Cmp(fee) <= 0 {
			continue
		}
		if selected.Value.IsZero() || bytes.Compare(p.TxID[:], point.TxID[:]) < 0 || (p.TxID == point.TxID && p.Index < point.Index) {
			selected, point = c, p
		}
	}
	if selected.Value.IsZero() {
		return nil, zero, utxo.ErrInput
	}
	value, err := selected.Value.Sub(fee)
	if err != nil {
		return nil, zero, err
	}
	body := utxo.Body{NetworkID: s.network, Inputs: []utxo.Outpoint{point}, Outputs: []utxo.Output{{OwnerID: to, Amount: value, ConditionType: utxo.ConditionMLDSA65}}}
	encoded, err := utxo.EncodeBody(body)
	if err != nil {
		return nil, zero, err
	}
	d := spendDigest(append([]byte(magic), encoded...), 0, selected)
	if err = mldsa65.SignTo(priv, d[:], []byte("QBTC/QNR1"), false, witness.Signature[:]); err != nil {
		return nil, zero, err
	}
	raw, err := utxo.EncodeTransaction(utxo.Transaction{Body: body, Witnesses: []utxo.Witness{witness}})
	if err != nil {
		return nil, zero, err
	}
	wire := append([]byte(magic), raw...)
	trial := candidates(s)
	if !trial.accept(wire) {
		return nil, zero, errInvalid
	}
	return wire, value, nil
}
