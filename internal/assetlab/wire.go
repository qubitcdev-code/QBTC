package assetlab

import (
	"crypto/sha256"
	"encoding/binary"
	"math/big"
	"slices"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

const (
	Issue    byte = 1
	Transfer byte = 2

	wireMagic     = "QAL1"
	signContext   = "QBTC/LAB/1"
	fixedBodySize = 186
	pointSize     = 36
	witnessSize   = mldsa65.PublicKeySize + mldsa65.SignatureSize
	maxTokens     = 16
)

// Body commits the native and token inputs in spending order.
type Body struct {
	Network               utxo.Hash
	Op                    byte
	Asset, Recipient      utxo.Hash
	Quantity, Fee, Change utxo.Amount
	Native                utxo.Outpoint
	Tokens                []utxo.Outpoint
}

// Transaction carries the authenticated signer and body-derived identifiers.
type Transaction struct {
	Body
	ID, Owner, IssuedID utxo.Hash
}

func hash(tag string, raw []byte) utxo.Hash {
	h := sha256.New()
	h.Write([]byte("QBTC/LAB/" + tag + "/1\x00"))
	h.Write(raw)
	return utxo.Hash(h.Sum(nil))
}

// Cross the v2 Amount API through its exact decimal representation. Its
// internal limbs are private, and conversion through uint64 would lose bits.
func appendAmount(dst []byte, a utxo.Amount) []byte {
	n, _ := new(big.Int).SetString(a.String(), 10)
	var raw [16]byte
	n.FillBytes(raw[:])
	slices.Reverse(raw[:])
	return append(dst, raw[:]...)
}

func readAmount(raw []byte) (utxo.Amount, error) {
	buf := [16]byte(raw)
	slices.Reverse(buf[:])
	return utxo.ParseAmount(new(big.Int).SetBytes(buf[:]).String())
}

func appendPoint(dst []byte, p utxo.Outpoint) []byte {
	dst = append(dst, p.TxID[:]...)
	return binary.LittleEndian.AppendUint32(dst, p.Index)
}

func readPoint(raw []byte) utxo.Outpoint {
	return utxo.Outpoint{TxID: utxo.Hash(raw[:32]), Index: binary.LittleEndian.Uint32(raw[32:])}
}

func (b Body) validate(owner utxo.Hash) error {
	if b.Quantity.IsZero() || b.Fee.IsZero() {
		return utxo.ErrAmount
	}
	switch b.Op {
	case Issue:
		if b.Asset != (utxo.Hash{}) || len(b.Tokens) != 0 {
			return utxo.ErrEncoding
		}
		if b.Recipient != owner {
			return utxo.ErrAuthorization
		}
	case Transfer:
		if b.Asset == (utxo.Hash{}) || len(b.Tokens) < 1 || len(b.Tokens) > maxTokens {
			return utxo.ErrEncoding
		}
	default:
		return utxo.ErrEncoding
	}
	for i, p := range b.Tokens {
		if p == b.Native || slices.Contains(b.Tokens[:i], p) {
			return utxo.ErrInput
		}
	}
	return nil
}

// Sign produces a deterministic ML-DSA-65 signature for a lab transaction.
func Sign(b Body, key *mldsa65.PrivateKey) ([]byte, error) {
	if key == nil {
		return nil, utxo.ErrAuthorization
	}
	var packed [mldsa65.PublicKeySize]byte
	key.Public().(*mldsa65.PublicKey).Pack(&packed)
	if err := b.validate(utxo.OwnerID(packed)); err != nil {
		return nil, err
	}

	raw := make([]byte, 0, fixedBodySize+pointSize*len(b.Tokens)+witnessSize)
	raw = append(raw, wireMagic...)
	raw = append(raw, b.Network[:]...)
	raw = append(raw, b.Op)
	raw = append(raw, b.Asset[:]...)
	raw = append(raw, b.Recipient[:]...)
	raw = appendAmount(raw, b.Quantity)
	raw = appendAmount(raw, b.Fee)
	raw = appendAmount(raw, b.Change)
	raw = appendPoint(raw, b.Native)
	raw = append(raw, byte(len(b.Tokens)))
	for _, p := range b.Tokens {
		raw = appendPoint(raw, p)
	}

	digest := hash("sign", raw)
	var sig [mldsa65.SignatureSize]byte
	if err := mldsa65.SignTo(key, digest[:], []byte(signContext), false, sig[:]); err != nil {
		return nil, err
	}
	raw = append(raw, packed[:]...)
	return append(raw, sig[:]...), nil
}

// Decode verifies exact framing and the signature. Network membership,
// input ownership, asset registration and conservation require ledger state.
func Decode(raw []byte) (Transaction, error) {
	if len(raw) < fixedBodySize+witnessSize || string(raw[:4]) != wireMagic {
		return Transaction{}, utxo.ErrEncoding
	}
	count := int(raw[fixedBodySize-1])
	size := fixedBodySize + count*pointSize
	if count > maxTokens || len(raw) != size+witnessSize {
		return Transaction{}, utxo.ErrEncoding
	}
	b := Body{Network: utxo.Hash(raw[4:36]), Op: raw[36], Asset: utxo.Hash(raw[37:69]),
		Recipient: utxo.Hash(raw[69:101]), Native: readPoint(raw[149:185])}
	for i, dst := range []*utxo.Amount{&b.Quantity, &b.Fee, &b.Change} {
		value, err := readAmount(raw[101+16*i:])
		if err != nil {
			return Transaction{}, err
		}
		*dst = value
	}
	for i := range count {
		b.Tokens = append(b.Tokens, readPoint(raw[fixedBodySize+i*pointSize:]))
	}

	packed := [mldsa65.PublicKeySize]byte(raw[size:])
	owner := utxo.OwnerID(packed)
	if err := b.validate(owner); err != nil {
		return Transaction{}, err
	}
	var public mldsa65.PublicKey
	public.Unpack(&packed)
	digest := hash("sign", raw[:size])
	if !mldsa65.Verify(&public, digest[:], []byte(signContext), raw[size+mldsa65.PublicKeySize:]) {
		return Transaction{}, utxo.ErrAuthorization
	}
	tx := Transaction{Body: b, ID: hash("tx", raw[:size]), Owner: owner}
	if b.Op == Issue {
		tx.IssuedID = hash("asset", raw[:size])
		if tx.IssuedID == (utxo.Hash{}) {
			return Transaction{}, utxo.ErrEncoding
		}
	}
	return tx, nil
}
