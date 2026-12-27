package qledger

import (
	"bytes"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

const spendContext = "QBTC/QNR2"

type Coin struct {
	Value utxo.Amount
	Owner utxo.Hash
	First int64
}

func (c Coin) encode() []byte {
	raw := c.Value.AtomicBytesLE()
	b := make([]byte, 0, 57)
	b = append(b, raw[:]...)
	b = append(b, utxo.ConditionMLDSA65)
	b = append(b, c.Owner[:]...)
	return le.AppendUint64(b, uint64(c.First))
}

func decodeCoin(b []byte) (Coin, error) {
	if len(b) != 57 || b[16] != utxo.ConditionMLDSA65 {
		return Coin{}, utxo.ErrEncoding
	}
	amount, err := readAmount(b[:16])
	first := int64(le.Uint64(b[49:]))
	if err != nil || amount.IsZero() || first < 1 {
		return Coin{}, errInvalid
	}
	return Coin{Value: amount, Owner: utxo.Hash(b[17:49]), First: first}, nil
}

func spendDigest(body []byte, i uint32, c Coin) utxo.Hash {
	return digest("spend", body, le.AppendUint32(nil, i), c.encode())
}

// transfer runs against a disposable block view. The caller enforces the
// block byte budget and discards the whole view on any failure.
func transfer(raw []byte, network utxo.Hash, height int64, remaining *int,
	lookup func(utxo.Outpoint) (Coin, error), spend func(utxo.Outpoint),
	create func(utxo.Hash, []Coin) error) (utxo.Amount, error) {
	return prepareTransfer(raw, network, height, remaining, lookup, spend, create, nil)
}

// A non-nil group is private to the disposable replay overlay. In that
// case these edits remain provisional until the full group passes.
func prepareTransfer(raw []byte, network utxo.Hash, height int64, remaining *int,
	lookup func(utxo.Outpoint) (Coin, error), spend func(utxo.Outpoint),
	create func(utxo.Hash, []Coin) error, checks *replayChecks) (utxo.Amount, error) {
	var zero utxo.Amount
	if len(raw) > utxo.MaxTransactionBytes || !bytes.HasPrefix(raw, []byte(magic)) {
		return zero, utxo.ErrEncoding
	}
	var buf utxo.TransactionBuffer
	tx, err := buf.Decode(raw[len(magic):])
	if err != nil {
		return zero, err
	}
	if tx.NetworkID != network {
		return zero, utxo.ErrNetwork
	}
	if len(tx.Inputs) > *remaining {
		return zero, utxo.ErrBlockLimit
	}
	body := raw[:len(raw)-len(tx.Inputs)*(mldsa65.PublicKeySize+mldsa65.SignatureSize)]
	seen := make(map[utxo.Outpoint]bool, len(tx.Inputs))
	var available utxo.Amount
	for i, p := range tx.Inputs {
		if seen[p] {
			return zero, utxo.ErrInput
		}
		seen[p] = true
		c, err := lookup(p)
		if err != nil {
			return zero, err
		}
		if c.First < 1 || c.First > height || c.Value.IsZero() {
			return zero, utxo.ErrInput
		}
		d := spendDigest(body, uint32(i), c)
		if checks != nil {
			if err := checks.stage(c.Owner, d, &tx.Witnesses[i]); err != nil {
				return zero, err
			}
		} else if !decodedSpenders.verify(c.Owner, d, &tx.Witnesses[i]) {
			return zero, utxo.ErrAuthorization
		}
		available, err = available.Add(c.Value)
		if err != nil {
			return zero, err
		}
	}
	outputs := make([]Coin, len(tx.Outputs))
	for i, o := range tx.Outputs {
		available, err = available.Sub(o.Amount)
		if err != nil || o.Amount.IsZero() {
			return zero, utxo.ErrAmount
		}
		outputs[i] = Coin{Value: o.Amount, Owner: o.OwnerID, First: height}
	}
	if available.IsZero() {
		return zero, utxo.ErrAmount
	}
	for _, p := range tx.Inputs {
		spend(p)
	}
	if err := create(digest("tx", body), outputs); err != nil {
		return zero, err
	}
	*remaining -= len(tx.Inputs)
	return available, nil
}

// SignOne signs a single-input, single-output local test transfer. Use the
// authenticated previous coin. A valid signature does not bypass its lock.
func SignOne(sk *mldsa65.PrivateKey, network utxo.Hash, p utxo.Outpoint, c Coin, to utxo.Hash, fee utxo.Amount) ([]byte, error) {
	if sk == nil || c.First < 1 {
		return nil, errInvalid
	}
	value, err := c.Value.Sub(fee)
	if err != nil || fee.IsZero() || value.IsZero() {
		return nil, utxo.ErrAmount
	}
	var w utxo.Witness
	sk.Public().(*mldsa65.PublicKey).Pack(&w.PublicKey)
	if utxo.OwnerID(w.PublicKey) != c.Owner {
		return nil, utxo.ErrAuthorization
	}
	b := utxo.Body{NetworkID: network, Inputs: []utxo.Outpoint{p}, Outputs: []utxo.Output{{Amount: value, ConditionType: utxo.ConditionMLDSA65, OwnerID: to}}}
	encoded, err := utxo.EncodeBody(b)
	if err != nil {
		return nil, err
	}
	body := append([]byte(magic), encoded...)
	d := spendDigest(body, 0, c)
	if err := mldsa65.SignTo(sk, d[:], []byte(spendContext), false, w.Signature[:]); err != nil {
		return nil, err
	}
	return append(append(body, w.PublicKey[:]...), w.Signature[:]...), nil
}
