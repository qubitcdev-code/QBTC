package qledger

import (
	"bytes"
	"time"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qincome"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

// Block must come from a host that verifies the decision and embedded commit.
type Block struct {
	Height       int64
	Time         time.Time
	Votes        []issuance.Vote
	Hash         utxo.Hash
	Transactions [][]byte
}

type State struct {
	network, block utxo.Hash
	at             time.Time
	height         int64
	validators     [4]issuance.Validator
	ledger         issuance.State
	counters       qclaims.Counters
	live           utxo.Amount
	changes        map[string][]byte
	// A private view into this store's derived nodes. The store serializes
	// access and detaches the view from public State copies. A nil index
	// resolves nodes from the original disk layouts.
	index *qtree.Resident
}

func (s State) NetworkID() utxo.Hash              { return s.network }
func (s State) Height() int64                     { return s.height }
func (s State) Totals() issuance.Totals           { return s.ledger.Totals() }
func (s State) Counters() qclaims.Counters        { return s.counters }
func (s State) Live() utxo.Amount                 { return s.live }
func (s State) Validators() [4]issuance.Validator { return s.validators }

func (s State) header() []byte {
	raw := append([]byte{}, s.network[:]...)
	raw = le.AppendUint64(raw, uint64(s.height))
	raw = append(raw, s.block[:]...)
	raw = le.AppendUint64(raw, uint64(s.at.Unix()))
	raw = le.AppendUint32(raw, uint32(s.at.Nanosecond()))
	t := s.Totals()
	for _, group := range [][]utxo.Amount{t.Issued[:], {t.Gross, t.Burned}, t.Rewards[:], s.counters.Fees[:], s.counters.Redeemed[:], {s.live}} {
		for _, a := range group {
			raw = append(raw, amountBytes(a)...)
		}
	}
	return raw
}
func coinKey(p utxo.Outpoint) []byte {
	return le.AppendUint32(append([]byte{'C'}, p.TxID[:]...), p.Index)
}
func idKey(id utxo.Hash) []byte { return append([]byte{'I'}, id[:]...) }

type recordReader func([]byte) ([]byte, error)

func (s *State) reader(tx *bolt.Tx) recordReader {
	if tx == nil {
		return nil // Genesis has only the initial overlay.
	}
	index := s.index
	if index != nil && !tx.Writable() {
		return index.ReadOnly(tx)
	}
	return func(k []byte) ([]byte, error) { return index.Get(tx, k) }
}

func (s State) get(tx *bolt.Tx, k []byte) ([]byte, error) {
	return s.overlay(s.reader(tx), k)
}

func (s *State) overlay(read recordReader, k []byte) ([]byte, error) {
	if v, ok := s.changes[string(k)]; ok || read == nil {
		return v, nil
	}
	return read(k)
}

func (s *State) create(tx *bolt.Tx, id utxo.Hash, coins []Coin) error {
	return s.createFrom(s.reader(tx), id, coins)
}

func (s *State) createFrom(read recordReader, id utxo.Hash, coins []Coin) error {
	key := idKey(id)
	if v, err := s.overlay(read, key); err != nil || v != nil {
		return utxo.ErrOutpoint
	}
	s.changes[string(key)] = []byte{1}
	for i, c := range coins {
		k := coinKey(utxo.Outpoint{TxID: id, Index: uint32(i)})
		if v, err := s.overlay(read, k); err != nil || v != nil {
			return utxo.ErrOutpoint
		}
		sum, err := s.live.Add(c.Value)
		if err != nil {
			return err
		}
		s.live = sum
		s.changes[string(k)] = c.encode()
	}
	return nil
}

func (s State) audit() error {
	left, err := s.counters.Outstanding(s.Totals())
	if err != nil {
		return err
	}
	sum, err := s.live.Add(left)
	if err != nil {
		return err
	}
	return s.ledger.Audit(sum)
}

func (s State) auditFull(tx *bolt.Tx) error {
	return s.auditRecords(func(visit func([]byte, []byte) error) error {
		return s.index.Walk(tx, visit)
	}, func(key []byte) ([]byte, error) {
		return s.index.Get(tx, key)
	})
}

// Use the same record and conservation checks on durable and portable
// state. Both sources must authenticate their complete tree separately.
func (s State) auditRecords(scan func(func([]byte, []byte) error) error, getID func([]byte) ([]byte, error)) error {
	var sum utxo.Amount
	var header bool
	err := scan(func(k, v []byte) error {
		switch {
		case bytes.Equal(k, []byte("H")):
			header = bytes.Equal(v, s.header())
		case len(k) == 33 && k[0] == 'I':
			if !bytes.Equal(v, []byte{1}) {
				return errInvalid
			}
		case len(k) == 37 && k[0] == 'C':
			c, err := decodeCoin(v)
			if err != nil {
				return err
			}
			id, err := getID(idKey(utxo.Hash(k[1:33])))
			if err != nil || !bytes.Equal(id, []byte{1}) {
				return errInvalid
			}
			sum, err = sum.Add(c.Value)
			return err
		default:
			return errInvalid
		}
		return nil
	})
	if err != nil || !header || sum != s.live {
		return errInvalid
	}
	return s.audit()
}

func (s State) execute(tx *bolt.Tx, b Block) (State, map[string][]byte, error) {
	return s.executeFrom(s.reader(tx), b)
}

// All execution paths, including independent reconstruction, use the same
// ordering, authorization, issuance and accounting rules.
func (s State) executeFrom(read recordReader, b Block) (State, map[string][]byte, error) {
	return s.executeBlock(read, b, nil)
}

func (s State) executeBlock(read recordReader, b Block, checks *replayChecks) (State, map[string][]byte, error) {
	if checks != nil && len(checks.pending) != 0 {
		return State{}, nil, errInvalid
	}
	if read == nil || b.Height < 1 || b.Height != s.height+1 || b.Hash == (utxo.Hash{}) || len(b.Votes) > 4 || len(b.Transactions) > utxo.MaxBlockInputs {
		return State{}, nil, errInvalid
	}
	raw, err := read([]byte("H"))
	if err != nil || !bytes.Equal(raw, s.header()) {
		return State{}, nil, errInvalid
	}
	s.height, s.at, s.block = b.Height, b.Time.UTC(), b.Hash
	s.changes = make(map[string][]byte)
	if err := s.apply(read, b, checks.forBlock(len(b.Transactions))); err != nil {
		return State{}, nil, err
	}
	changes := s.changes
	changes["H"] = s.header()
	s.changes = nil
	return s, changes, nil
}

func (s *State) apply(read recordReader, b Block, checks *replayChecks) error {
	var owners [4]utxo.Hash
	for i, v := range s.validators {
		owners[i] = v.Owner
	}
	batch := qclaims.New(s.network, b.Height, owners, s.counters, s.Totals())
	fees, err := s.prepareTransactions(read, b, &batch, checks)
	// All staged checks precede the first preparation error in serial
	// order. Drain even a partial transaction and prefer an earlier bad
	// signature. No provisional edits or fees may leave this overlay.
	if checks != nil && !checks.finish() {
		return utxo.ErrAuthorization
	}
	if err != nil {
		return err
	}
	var eligible [4]bool
	for i, v := range b.Votes {
		eligible[i] = v.Flag == types.BlockIDFlagCommit
	}
	credits, burn, err := qincome.Split(fees, eligible)
	if err != nil {
		return err
	}
	counters, charge := batch.Result()
	for i, v := range credits {
		counters.Fees[i], err = counters.Fees[i].Add(v)
		if err != nil {
			return err
		}
	}
	s.counters = counters
	burn, err = burn.Add(charge)
	if err != nil {
		return err
	}
	s.ledger, err = s.ledger.Advance(b.Height, s.at, b.Votes, burn)
	if err != nil {
		return err
	}
	return s.audit()
}

func (s *State) prepareTransactions(read recordReader, b Block, batch *qclaims.Batch, checks *replayChecks) (utxo.Amount, error) {
	var fees utxo.Amount
	remaining, size := utxo.MaxBlockInputs, utxo.MaxBlockTxBytes
	lookup := func(p utxo.Outpoint) (Coin, error) {
		v, err := s.overlay(read, coinKey(p))
		if err != nil {
			return Coin{}, err
		}
		c, err := decodeCoin(v)
		if err != nil {
			return Coin{}, err
		}
		// The overlay is discarded in full if authorization or any later check fails.
		s.live, err = s.live.Sub(c.Value)
		return c, err
	}
	spend := func(p utxo.Outpoint) { s.changes[string(coinKey(p))] = nil }
	create := func(id utxo.Hash, out []Coin) error { return s.createFrom(read, id, out) }
	for _, raw := range b.Transactions {
		if remaining <= 0 || len(raw) > size || len(raw) > utxo.MaxTransactionBytes {
			return fees, utxo.ErrBlockLimit
		}
		size -= len(raw)
		if bytes.HasPrefix(raw, []byte(qclaims.Magic)) {
			out, err := batch.Accept(raw)
			if err != nil {
				return fees, err
			}
			remaining--
			if err = create(out.ID, []Coin{{Value: out.Value, Owner: out.Owner, First: out.First}}); err != nil {
				return fees, err
			}
			continue
		}
		fee, err := prepareTransfer(raw, s.network, s.height, &remaining, lookup, spend, create, checks)
		if err != nil {
			return fees, err
		}
		fees, err = fees.Add(fee)
		if err != nil {
			return fees, err
		}
	}
	return fees, nil
}
