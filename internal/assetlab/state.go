// Package assetlab implements the isolated QAL1 experiment. Ordinary QBTC
// nodes do not import this package or accept its transactions.
package assetlab

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	utxo "github.com/qubitcdev-code/QBTC"
)

// Output holds one native or issued asset. The zero asset ID denotes QBTC.
type Output struct {
	Asset, Owner utxo.Hash
	Amount       utxo.Amount
}

// State is an in-memory experimental ledger. Callers must serialize access.
type State struct {
	Network               utxo.Hash
	Height                uint64
	GenesisSupply, Burned utxo.Amount
	Assets                map[utxo.Hash]utxo.Amount
	Outputs               map[utxo.Outpoint]Output
}

// New starts from the experimental network ID and ordered native allocations.
func New(network utxo.Hash, allocations []utxo.Output) (*State, error) {
	if len(allocations) == 0 || len(allocations) > math.MaxUint16 {
		return nil, utxo.ErrGenesis
	}
	s := &State{Network: network, Assets: make(map[utxo.Hash]utxo.Amount), Outputs: make(map[utxo.Outpoint]Output)}
	id := hash("genesis", network[:])
	for i, o := range allocations {
		if o.ConditionType != utxo.ConditionMLDSA65 || o.Amount.IsZero() {
			return nil, utxo.ErrGenesis
		}
		total, err := s.GenesisSupply.Add(o.Amount)
		if err != nil {
			return nil, err
		}
		s.GenesisSupply = total
		s.Outputs[utxo.Outpoint{TxID: id, Index: uint32(i)}] = Output{Owner: o.OwnerID, Amount: o.Amount}
	}
	return s, nil
}

// Validate checks the native and per-asset conservation rules independently.
func (s *State) Validate() error {
	if s.GenesisSupply.IsZero() || s.Height > math.MaxInt64 || s.Assets == nil || s.Outputs == nil ||
		uint64(len(s.Assets)) > math.MaxUint32 || uint64(len(s.Outputs)) > math.MaxUint32 {
		return errors.New("invalid experimental state")
	}
	totals := map[utxo.Hash]utxo.Amount{{}: s.Burned}
	for _, o := range s.Outputs {
		if o.Amount.IsZero() {
			return utxo.ErrAmount
		}
		total, err := totals[o.Asset].Add(o.Amount)
		if err != nil {
			return err
		}
		totals[o.Asset] = total
	}
	if totals[utxo.Hash{}] != s.GenesisSupply {
		return errors.New("native supply mismatch")
	}
	delete(totals, utxo.Hash{})
	if !maps.Equal(totals, s.Assets) {
		return errors.New("asset supply mismatch")
	}
	return nil
}

type budget struct{ size, inputs int }

func (b *budget) charge(size, inputs int) error {
	if size < 0 || inputs < 0 || size > utxo.MaxBlockTxBytes-b.size || inputs > utxo.MaxBlockInputs-b.inputs {
		return utxo.ErrBlockLimit
	}
	b.size += size
	b.inputs += inputs
	return nil
}

// ApplyBlock publishes the candidate only after every transaction succeeds.
// A rejected suffix cannot leave the valid prefix or any fees behind.
func (s *State) ApplyBlock(height uint64, txs [][]byte) error {
	if height == 0 || height > math.MaxInt64 || height != s.Height+1 {
		return utxo.ErrHeight
	}
	if err := s.Validate(); err != nil {
		return err
	}
	next := *s
	next.Assets = maps.Clone(s.Assets)
	next.Outputs = maps.Clone(s.Outputs)
	next.Height = height
	var used budget
	for i, raw := range txs {
		tx, err := Decode(raw)
		if err != nil {
			return fmt.Errorf("transaction %d: %w", i, err)
		}
		if err := used.charge(len(raw), 1+len(tx.Tokens)); err != nil {
			return err
		}
		if err := next.apply(tx); err != nil {
			return fmt.Errorf("transaction %d: %w", i, err)
		}
		if err := next.Validate(); err != nil {
			return err
		}
	}
	*s = next
	return nil
}

// apply operates only on a private block candidate and a verified transaction.
func (s *State) apply(tx Transaction) error {
	if tx.Network != s.Network {
		return utxo.ErrNetwork
	}
	native, ok := s.Outputs[tx.Native]
	if !ok || native.Asset != (utxo.Hash{}) || native.Owner != tx.Owner {
		return utxo.ErrInput
	}
	change, err := native.Amount.Sub(tx.Fee)
	if err != nil || change != tx.Change {
		return utxo.ErrAmount
	}
	burned, err := s.Burned.Add(tx.Fee)
	if err != nil {
		return err
	}
	var remainder utxo.Amount
	asset := tx.Asset
	switch tx.Op {
	case Issue:
		asset = tx.IssuedID
		if _, exists := s.Assets[asset]; exists || asset == (utxo.Hash{}) {
			return errors.New("invalid or existing asset ID")
		}
	case Transfer:
		if _, ok := s.Assets[asset]; !ok {
			return errors.New("unknown asset")
		}
		var sum utxo.Amount
		for _, p := range tx.Tokens {
			o, ok := s.Outputs[p]
			if !ok || o.Asset != asset || o.Owner != tx.Owner {
				return utxo.ErrInput
			}
			sum, err = sum.Add(o.Amount)
			if err != nil {
				return err
			}
		}
		remainder, err = sum.Sub(tx.Quantity)
		if err != nil {
			return err
		}
	default:
		return utxo.ErrEncoding
	}
	outputs := [3]Output{
		{Owner: tx.Owner, Amount: change},
		{Asset: asset, Owner: tx.Recipient, Amount: tx.Quantity},
		{Asset: asset, Owner: tx.Owner, Amount: remainder},
	}
	for i, out := range outputs {
		if out.Amount.IsZero() {
			continue
		}
		p := utxo.Outpoint{TxID: tx.ID, Index: uint32(i)}
		if _, ok := s.Outputs[p]; ok {
			return utxo.ErrOutpoint
		}
		s.Outputs[p] = out
	}
	if tx.Op == Issue {
		s.Assets[asset] = tx.Quantity
	}
	delete(s.Outputs, tx.Native)
	for _, p := range tx.Tokens {
		delete(s.Outputs, p)
	}
	s.Burned = burned
	return nil
}

// AppHash commits the canonical QAL1 state of an initialized, valid ledger.
func (s *State) AppHash() utxo.Hash {
	return hash("state", s.canonical())
}

func (s *State) canonical() []byte {
	raw := binary.LittleEndian.AppendUint64(s.Network[:], s.Height)
	raw = appendAmount(raw, s.Burned)
	raw = binary.LittleEndian.AppendUint32(raw, uint32(len(s.Assets)))
	for _, id := range slices.SortedFunc(maps.Keys(s.Assets), func(a, b utxo.Hash) int { return bytes.Compare(a[:], b[:]) }) {
		raw = append(raw, id[:]...)
		raw = appendAmount(raw, s.Assets[id])
	}
	raw = binary.LittleEndian.AppendUint32(raw, uint32(len(s.Outputs)))
	for _, p := range slices.SortedFunc(maps.Keys(s.Outputs), func(a, b utxo.Outpoint) int {
		if c := bytes.Compare(a.TxID[:], b.TxID[:]); c != 0 {
			return c
		}
		return cmp.Compare(a.Index, b.Index)
	}) {
		o := s.Outputs[p]
		raw = appendPoint(raw, p)
		raw = append(raw, o.Asset[:]...)
		raw = append(raw, o.Owner[:]...)
		raw = appendAmount(raw, o.Amount)
	}
	return raw
}
