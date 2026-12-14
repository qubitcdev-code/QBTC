package nativelab

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"io"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
)

type Coin struct {
	Value utxo.Amount
	Owner utxo.Hash
	First int64
}

func (c Coin) encode() []byte {
	b := append(amountBytes(c.Value), utxo.ConditionMLDSA65)
	b = append(b, c.Owner[:]...)
	return le.AppendUint64(b, uint64(c.First))
}

type Block struct {
	Height       int64
	Hash         utxo.Hash
	Time         time.Time
	Votes        []issuance.Vote
	Transactions [][]byte
}

type State struct {
	network, block utxo.Hash
	height         int64
	at             time.Time
	validators     [4]issuance.Validator
	ledger         issuance.State
	coins          map[utxo.Outpoint]Coin
	created        map[utxo.Hash]struct{}
}

func (s *State) NetworkID() utxo.Hash                { return s.network }
func (s *State) Height() int64                       { return s.height }
func (s *State) Totals() issuance.Totals             { return s.ledger.Totals() }
func (s *State) Lookup(p utxo.Outpoint) (Coin, bool) { c, ok := s.coins[p]; return c, ok }

func (s *State) create(id utxo.Hash, outputs []Coin) error {
	if _, ok := s.created[id]; ok {
		return utxo.ErrOutpoint
	}
	s.created[id] = struct{}{}
	for i, c := range outputs {
		p := utxo.Outpoint{TxID: id, Index: uint32(i)}
		if _, ok := s.coins[p]; ok {
			return utxo.ErrOutpoint
		}
		s.coins[p] = c
	}
	return nil
}

func (s *State) audit() error {
	var sum utxo.Amount
	for p, c := range s.coins {
		if _, ok := s.created[p.TxID]; !ok || c.Value.IsZero() || c.First < 1 {
			return errInvalid
		}
		var err error
		sum, err = sum.Add(c.Value)
		if err != nil {
			return err
		}
	}
	return s.ledger.Audit(sum)
}

func spendDigest(body []byte, i uint32, c Coin) utxo.Hash {
	return digest("spend", body, le.AppendUint32(nil, i), c.encode())
}

// transfer mutates a private block copy. Any error discards the entire copy.
func (s *State) transfer(raw []byte, remaining *int) (utxo.Amount, error) {
	var zero utxo.Amount
	if len(raw) > utxo.MaxTransactionBytes || !bytes.HasPrefix(raw, []byte(magic)) {
		return zero, utxo.ErrEncoding
	}
	tx, err := utxo.DecodeTransaction(raw[len(magic):])
	if err != nil {
		return zero, err
	}
	if tx.NetworkID != s.network {
		return zero, utxo.ErrNetwork
	}
	if len(tx.Inputs) > *remaining {
		return zero, utxo.ErrBlockLimit
	}
	*remaining -= len(tx.Inputs)
	body := raw[:len(raw)-len(tx.Inputs)*(mldsa65.PublicKeySize+mldsa65.SignatureSize)]
	id := digest("tx", body)
	if _, ok := s.created[id]; ok {
		return zero, utxo.ErrOutpoint
	}
	var available utxo.Amount
	for i, p := range tx.Inputs {
		c, ok := s.coins[p]
		if !ok || c.First > s.height {
			return zero, utxo.ErrInput
		}
		w := tx.Witnesses[i]
		d := spendDigest(body, uint32(i), c)
		var pk mldsa65.PublicKey
		pk.Unpack(&w.PublicKey)
		if utxo.OwnerID(w.PublicKey) != c.Owner || !mldsa65.Verify(&pk, d[:], []byte("QBTC/QNR1"), w.Signature[:]) {
			return zero, utxo.ErrAuthorization
		}
		available, err = available.Add(c.Value)
		if err != nil {
			return zero, err
		}
		delete(s.coins, p)
	}
	outputs := make([]Coin, len(tx.Outputs))
	for i, o := range tx.Outputs {
		available, err = available.Sub(o.Amount)
		if err != nil || o.Amount.IsZero() {
			return zero, utxo.ErrAmount
		}
		outputs[i] = Coin{Value: o.Amount, Owner: o.OwnerID, First: s.height}
	}
	if available.IsZero() {
		return zero, utxo.ErrAmount
	}
	return available, s.create(id, outputs)
}

// Apply returns a fresh immutable snapshot or the original state on failure.
func (s *State) Apply(b Block) (*State, error) {
	if b.Height < 1 || b.Height != s.height+1 || b.Hash == (utxo.Hash{}) || len(b.Transactions) > utxo.MaxBlockInputs {
		return s, errInvalid
	}
	next := *s
	next.height, next.block, next.at = b.Height, b.Hash, b.Time.UTC()
	next.coins, next.created = maps.Clone(s.coins), maps.Clone(s.created)
	size, remaining := 0, utxo.MaxBlockInputs
	var fees utxo.Amount
	for _, raw := range b.Transactions {
		if len(raw) > utxo.MaxBlockTxBytes-size {
			return s, utxo.ErrBlockLimit
		}
		size += len(raw)
		fee, err := next.transfer(raw, &remaining)
		if err != nil {
			return s, err
		}
		fees, err = fees.Add(fee)
		if err != nil {
			return s, err
		}
	}
	ledger, err := s.ledger.Advance(b.Height, next.at, b.Votes, fees)
	if err != nil {
		return s, err
	}
	next.ledger = ledger
	before := s.Totals()
	for i, total := range next.Totals().Rewards {
		gain, err := total.Sub(before.Rewards[i])
		if err != nil {
			return s, err
		}
		if gain.IsZero() {
			continue
		}
		if b.Height == math.MaxInt64 {
			return s, errInvalid
		}
		id := digest("reward", s.network[:], le.AppendUint64(nil, uint64(b.Height)), []byte{byte(i)})
		c := Coin{Value: gain, Owner: s.validators[i].Owner, First: b.Height + 1}
		if err := next.create(id, []Coin{c}); err != nil {
			return s, err
		}
	}
	if err := next.audit(); err != nil {
		return s, err
	}
	return &next, nil
}

func (s *State) AppHash() utxo.Hash {
	h := sha256.New()
	h.Write([]byte("QBTC/QNR1/state\x00"))
	s.writeState(h)
	return utxo.Hash(h.Sum(nil))
}

// writeState targets only in-memory buffers and hash writers.
func (s *State) writeState(h io.Writer) {
	h.Write(s.network[:])
	h.Write(le.AppendUint64(nil, uint64(s.height)))
	h.Write(s.block[:])
	h.Write(le.AppendUint64(nil, uint64(s.at.Unix())))
	h.Write(le.AppendUint32(nil, uint32(s.at.Nanosecond())))
	t := s.Totals()
	for _, a := range t.Issued {
		h.Write(amountBytes(a))
	}
	h.Write(amountBytes(t.Gross))
	h.Write(amountBytes(t.Burned))
	for _, a := range t.Rewards {
		h.Write(amountBytes(a))
	}
	h.Write(le.AppendUint64(nil, uint64(len(s.created))))
	for _, id := range slices.SortedFunc(maps.Keys(s.created), func(a, b utxo.Hash) int { return bytes.Compare(a[:], b[:]) }) {
		h.Write(id[:])
	}
	h.Write(le.AppendUint64(nil, uint64(len(s.coins))))
	for _, p := range slices.SortedFunc(maps.Keys(s.coins), func(a, b utxo.Outpoint) int {
		if a.TxID != b.TxID {
			return bytes.Compare(a.TxID[:], b.TxID[:])
		}
		return cmp.Compare(a.Index, b.Index)
	}) {
		h.Write(p.TxID[:])
		h.Write(le.AppendUint32(nil, p.Index))
		h.Write(s.coins[p].encode())
	}
}
