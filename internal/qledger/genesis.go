// Package qledger implements the disposable QNR2 ledger. The caller must
// authenticate the manifest, block identity, time and embedded commit.
package qledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"math/big"
	"slices"
	"time"

	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
)

const (
	magic         = "QNR2"
	validatorSize = ml.PubKeySize + 8 + 32
	headerSize    = 4 + 32 + 8 + 4*validatorSize + 4
	grantSize     = 1 + 16 + 32 + 8
	maxGrants     = 4096
)

var le = binary.LittleEndian
var errInvalid = errors.New("invalid QNR2 transition")

func digest(label string, parts ...[]byte) utxo.Hash {
	h := sha256.New()
	h.Write([]byte("QBTC/QNR2/" + label + "\x00"))
	for _, part := range parts {
		h.Write(part)
	}
	return utxo.Hash(h.Sum(nil))
}

func readAmount(b []byte) (utxo.Amount, error) {
	raw := [16]byte(b)
	slices.Reverse(raw[:])
	return utxo.ParseAmount(new(big.Int).SetBytes(raw[:]).String())
}

func amountBytes(a utxo.Amount) []byte {
	n, _ := new(big.Int).SetString(a.String(), 10)
	raw := n.FillBytes(make([]byte, 16))
	slices.Reverse(raw)
	return raw
}

// GrantCount returns the number of independent grants in a valid manifest.
func GrantCount(raw []byte) (int, error) {
	if len(raw) < headerSize || !bytes.HasPrefix(raw, []byte(magic)) {
		return 0, utxo.ErrGenesis
	}
	count := le.Uint32(raw[headerSize-4:])
	if count == 0 || count > maxGrants || len(raw) != headerSize+int(count)*grantSize {
		return 0, utxo.ErrGenesis
	}
	return int(count), nil
}

// New derives the network from the exact binary manifest. Never let the
// engine replace a zero time with local wall time.
func New(raw []byte) (*State, error) {
	count, err := GrantCount(raw)
	if err != nil {
		return nil, err
	}
	t := time.Unix(int64(le.Uint64(raw[36:])), 0).UTC()
	if t.IsZero() || t.Year() < 1 || t.Year() > 9899 {
		return nil, utxo.ErrGenesis
	}
	s := &State{network: digest("network", raw), at: t, changes: make(map[string][]byte)}
	for i := range s.validators {
		b := raw[44+i*validatorSize:]
		key, err := ml.NewPubKeyFromBytes(b[:ml.PubKeySize])
		if err != nil {
			return nil, utxo.ErrGenesis
		}
		power := le.Uint64(b[ml.PubKeySize:])
		if power > math.MaxInt64 || (i > 0 && int64(power) != s.validators[0].Power) {
			return nil, utxo.ErrGenesis
		}
		s.validators[i] = issuance.Validator{Address: [20]byte(key.Address()), Power: int64(power), Owner: utxo.Hash(b[ml.PubKeySize+8:])}
	}
	grants := make([]issuance.Grant, count)
	for i := range grants {
		b := raw[headerSize+i*grantSize:]
		value, err := readAmount(b[1:17])
		first := le.Uint64(b[49:])
		if err != nil || first == 0 || first > math.MaxInt64 {
			return nil, utxo.ErrGenesis
		}
		id := digest("grant", s.network[:], le.AppendUint32(nil, uint32(i)))
		grants[i] = issuance.Grant{ID: id, Pool: issuance.Pool(b[0]), Value: value}
		if err := s.create(nil, id, []Coin{{Value: value, Owner: utxo.Hash(b[17:49]), First: int64(first)}}); err != nil {
			return nil, utxo.ErrGenesis
		}
	}
	ledger, err := issuance.New(t, s.validators, grants)
	if err != nil {
		return nil, utxo.ErrGenesis
	}
	s.ledger = ledger
	if err := s.audit(); err != nil {
		return nil, utxo.ErrGenesis
	}
	s.changes["H"] = s.header()
	return s, nil
}
