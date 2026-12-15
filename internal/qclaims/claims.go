// Package qclaims verifies QNR2 claims against a frozen parent snapshot.
package qclaims

import (
	"bytes"
	"crypto/sha256"
	"math"
	"math/big"
	"slices"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
)

const (
	Magic    = "QRC2"
	domain   = "QBTC/QNR2"
	bodySize = 4 + 32 + 1 + 16 + 16
	WireSize = bodySize + mldsa65.PublicKeySize + mldsa65.SignatureSize
)

// Counters complement the cumulative subsidies already tracked by issuance.
type Counters struct {
	Fees, Redeemed [4]utxo.Amount
}

func (c Counters) Outstanding(t issuance.Totals) (utxo.Amount, error) {
	var sum, fees utxo.Amount
	for i, s := range t.Rewards {
		e, err := s.Add(c.Fees[i])
		if err != nil {
			return utxo.Amount{}, err
		}
		left, err := e.Sub(c.Redeemed[i])
		if err != nil {
			return utxo.Amount{}, err
		}
		sum, err = sum.Add(left)
		if err != nil {
			return utxo.Amount{}, err
		}
		fees, err = fees.Add(c.Fees[i])
		if err != nil {
			return utxo.Amount{}, err
		}
	}
	if fees.Cmp(t.Burned) > 0 {
		return utxo.Amount{}, utxo.ErrAmount
	}
	return sum, nil
}

type Output struct {
	ID, Owner utxo.Hash
	Value     utxo.Amount
	First     int64
}

// Batch is a disposable value. Only publish Counters and outputs together
// after checking block limits, ID uniqueness and the final monetary audit.
type Batch struct {
	parent  Counters
	totals  issuance.Totals
	owners  [4]utxo.Hash
	network utxo.Hash
	height  int64
	used    [4]bool
}

func New(network utxo.Hash, height int64, owners [4]utxo.Hash, c Counters, t issuance.Totals) Batch {
	return Batch{parent: c, totals: t, owners: owners, network: network, height: height}
}

func (b Batch) Result() (Counters, utxo.Amount) {
	var n uint64
	for _, used := range b.used {
		if used {
			n++
		}
	}
	return b.parent, utxo.AmountFromUint64(n)
}

func digest(label string, body []byte) utxo.Hash {
	return sha256.Sum256(append([]byte(domain+"/"+label+"\x00"), body...))
}

func put(a utxo.Amount) []byte {
	n, _ := new(big.Int).SetString(a.String(), 10)
	raw := n.FillBytes(make([]byte, 16))
	slices.Reverse(raw)
	return raw
}

func read(raw [16]byte) (utxo.Amount, error) {
	slices.Reverse(raw[:])
	return utxo.ParseAmount(new(big.Int).SetBytes(raw[:]).String())
}

func Sign(sk *mldsa65.PrivateKey, network utxo.Hash, slot byte, old, target utxo.Amount) ([]byte, error) {
	if sk == nil || slot >= 4 {
		return nil, utxo.ErrAuthorization
	}
	raw := append([]byte(Magic), network[:]...)
	raw = append(raw, slot)
	raw = append(raw, put(old)...)
	raw = append(raw, put(target)...)
	d := digest("claim", raw)
	var w utxo.Witness
	sk.Public().(*mldsa65.PublicKey).Pack(&w.PublicKey)
	if err := mldsa65.SignTo(sk, d[:], []byte(domain), false, w.Signature[:]); err != nil {
		return nil, err
	}
	return append(append(raw, w.PublicKey[:]...), w.Signature[:]...), nil
}

func (b *Batch) Accept(raw []byte) (Output, error) {
	if len(raw) != WireSize || !bytes.HasPrefix(raw, []byte(Magic)) || b.height < 1 || b.height == math.MaxInt64 {
		return Output{}, utxo.ErrEncoding
	}
	if utxo.Hash(raw[4:36]) != b.network {
		return Output{}, utxo.ErrNetwork
	}
	i := raw[36]
	if i >= 4 || b.used[i] {
		return Output{}, utxo.ErrInput
	}
	old, err := read([16]byte(raw[37:53]))
	if err != nil || old != b.parent.Redeemed[i] {
		return Output{}, utxo.ErrInput
	}
	target, err := read([16]byte(raw[53:bodySize]))
	if err != nil {
		return Output{}, err
	}
	ceiling, err := b.totals.Rewards[i].Add(b.parent.Fees[i])
	if err != nil || target.Cmp(ceiling) > 0 {
		return Output{}, utxo.ErrAmount
	}
	gross, err := target.Sub(old)
	if err != nil {
		return Output{}, err
	}
	value, err := gross.Sub(utxo.AmountFromUint64(1))
	if err != nil || value.IsZero() {
		return Output{}, utxo.ErrAmount
	}
	key := [mldsa65.PublicKeySize]byte(raw[bodySize:])
	var pk mldsa65.PublicKey
	pk.Unpack(&key)
	d := digest("claim", raw[:bodySize])
	if utxo.OwnerID(key) != b.owners[i] || !mldsa65.Verify(&pk, d[:], []byte(domain), raw[bodySize+mldsa65.PublicKeySize:]) {
		return Output{}, utxo.ErrAuthorization
	}
	b.used[i] = true
	b.parent.Redeemed[i] = target
	return Output{ID: digest("claim-id", raw[:bodySize]), Owner: b.owners[i], Value: value, First: b.height + 1}, nil
}
