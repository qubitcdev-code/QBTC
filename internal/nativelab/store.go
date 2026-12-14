package nativelab

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	bolt "go.etcd.io/bbolt"
)

var bucket = []byte("QNR1/journal/1")
var head = []byte("head")
var errStore = errors.New("inconsistent QNR1 journal")
var errConflict = errors.New("conflicting QNR1 execution request")

type checkpoint struct {
	state             *State
	request, response []byte
	chain             utxo.Hash
}

// Store retains a replayable history of exact ABCI requests and responses
// and the latest full state. The caller authenticates the decided blocks.
type Store struct {
	mu      sync.Mutex
	db      *bolt.DB
	genesis *State
	setHash []byte
	durable checkpoint
	pending *checkpoint
	failure error
}

func (c checkpoint) snapshot() []byte {
	var b bytes.Buffer
	b.Write(c.chain[:])
	if c.state != nil {
		c.state.writeState(&b)
	}
	return b.Bytes()
}

func (c checkpoint) record() []byte {
	raw := le.AppendUint32(nil, uint32(len(c.request)))
	raw = append(raw, c.request...)
	return append(raw, c.response...)
}

func heightKey(h int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(h)) }

func create(path string, initial checkpoint) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".qnr1-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Close(); err != nil {
		return err
	}
	db, err := bolt.Open(f.Name(), 0600, nil)
	if err != nil {
		return err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket(bucket)
		if err != nil {
			return err
		}
		return b.Put(head, initial.snapshot())
	})
	closeErr := db.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(f.Name(), path)
}

// Open checks existing data read-only before taking the exclusive writer lock.
// Rebuild all effects from trusted genesis on restart. This favors verification
// over startup speed for the short-lived experiment.
func Open(path string, manifest []byte) (*Store, error) {
	g, err := New(manifest)
	if err != nil {
		return nil, err
	}
	var vals []*types.Validator
	for i, v := range g.validators {
		start := 44 + i*validatorSize
		key, err := ml.NewPubKeyFromBytes(manifest[start : start+ml.PubKeySize])
		if err != nil {
			return nil, err
		}
		vals = append(vals, types.NewValidator(key, v.Power))
	}
	s := &Store{genesis: g, setHash: types.NewValidatorSet(vals).Hash()}
	st, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		if err = create(path, s.initial()); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case !st.Mode().IsRegular() || st.Size() == 0:
		return nil, errStore
	default:
		db, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
		if err != nil {
			return nil, err
		}
		err = s.restore(db)
		closeErr := db.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	s.db = db
	if err = s.restore(db); err == nil {
		err = db.Sync()
	}
	if err == nil {
		var dir *os.File
		dir, err = os.Open(filepath.Dir(path))
		if err == nil {
			err = dir.Sync()
			dir.Close()
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initial() checkpoint {
	return checkpoint{chain: digest("store", s.genesis.network[:])}
}

func (s *Store) initialized() checkpoint {
	return checkpoint{state: s.genesis, chain: digest("init", s.genesis.network[:])}
}

func (s *Store) restore(db *bolt.DB) error {
	return db.View(func(tx *bolt.Tx) error {
		if err := tx.ForEach(func(k []byte, _ *bolt.Bucket) error {
			if !bytes.Equal(k, bucket) {
				return errStore
			}
			return nil
		}); err != nil {
			return err
		}
		b := tx.Bucket(bucket)
		if b == nil {
			return errStore
		}
		current := s.initial()
		if !bytes.Equal(b.Get(head), current.snapshot()) {
			current = s.initialized()
		}
		err := b.ForEach(func(k, record []byte) error {
			if bytes.Equal(k, head) {
				return nil
			}
			if current.state == nil || !bytes.Equal(k, heightKey(current.state.height+1)) || len(record) < 4 {
				return errStore
			}
			n := int(le.Uint32(record))
			if n <= 0 || n > len(record)-4 {
				return errStore
			}
			var req abci.RequestFinalizeBlock
			if req.Unmarshal(record[4:4+n]) != nil {
				return errStore
			}
			next, err := s.execute(current, &req)
			if err != nil || !bytes.Equal(record, next.record()) {
				return errStore
			}
			current = next
			return nil
		})
		if err != nil {
			return err
		}
		if !bytes.Equal(current.snapshot(), b.Get(head)) {
			return errStore
		}
		s.durable = current
		return nil
	})
}

func (s *Store) execute(prev checkpoint, r *abci.RequestFinalizeBlock) (checkpoint, error) {
	var empty checkpoint
	if len(r.Hash) != 32 || !bytes.Equal(r.NextValidatorsHash, s.setHash) || r.DecidedLastCommit.Round < 0 || (r.Height == 1 && r.DecidedLastCommit.Round != 0) {
		return empty, errInvalid
	}
	found := false
	for _, v := range s.genesis.validators {
		if bytes.Equal(v.Address[:], r.ProposerAddress) {
			found = true
		}
	}
	if !found {
		return empty, errInvalid
	}
	b := Block{Height: r.Height, Hash: utxo.Hash(r.Hash), Time: r.Time, Transactions: r.Txs}
	for _, v := range r.DecidedLastCommit.Votes {
		if len(v.Validator.Address) != 20 || v.BlockIdFlag < cmt.BlockIDFlagAbsent || v.BlockIdFlag > cmt.BlockIDFlagNil {
			return empty, errInvalid
		}
		b.Votes = append(b.Votes, issuance.Vote{Address: [20]byte(v.Validator.Address), Power: v.Validator.Power, Flag: types.BlockIDFlag(v.BlockIdFlag)})
	}
	state, err := prev.state.Apply(b)
	if err != nil {
		return empty, err
	}
	app := state.AppHash()
	result := abci.ResponseFinalizeBlock{AppHash: app[:]}
	for range r.Txs {
		result.TxResults = append(result.TxResults, &abci.ExecTxResult{})
	}
	raw, err := r.Marshal()
	if err != nil {
		return empty, err
	}
	response, err := result.Marshal()
	if err != nil {
		return empty, err
	}
	next := checkpoint{state: state, request: raw, response: response}
	next.chain = digest("record", prev.chain[:], next.record())
	return next, nil
}

func (s *Store) persist(c checkpoint) error {
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucket)
		if c.state.height > 0 {
			k := heightKey(c.state.height)
			if b.Get(k) != nil {
				return errStore
			}
			if err := b.Put(k, c.record()); err != nil {
				return err
			}
		}
		return b.Put(head, c.snapshot())
	})
	if err != nil {
		s.failure = fmt.Errorf("%w: %w", utxo.ErrCommitUncertain, err)
		return s.failure
	}
	s.durable = c
	s.pending = nil
	return nil
}

func (s *Store) InitChain(network utxo.Hash) (utxo.Hash, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return utxo.Hash{}, s.failure
	}
	if network != s.genesis.network {
		return utxo.Hash{}, utxo.ErrGenesis
	}
	if s.pending != nil || s.durable.state != nil && s.durable.state.height != 0 {
		return utxo.Hash{}, utxo.ErrHeight
	}
	if s.durable.state == nil {
		if err := s.persist(s.initialized()); err != nil {
			return utxo.Hash{}, err
		}
	}
	return s.genesis.AppHash(), nil
}

func (s *Store) Snapshot() (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return nil, s.failure
	}
	if s.durable.state == nil {
		return nil, utxo.ErrUninitialized
	}
	// External callers may overwrite the returned struct. The private maps
	// are immutable once published and Apply clones them before writing.
	view := *s.durable.state
	return &view, nil
}

func (s *Store) Finalize(r *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return nil, s.failure
	}
	if s.durable.state == nil {
		return nil, utxo.ErrUninitialized
	}
	if r == nil || r.Height < 1 {
		return nil, errInvalid
	}
	// Historical replies are read-only. Never allow a stale Finalize to
	// pair its Commit with a different pending block.
	if s.pending == nil && r.Height < s.durable.state.height {
		raw, err := r.Marshal()
		if err != nil {
			return nil, err
		}
		var response abci.ResponseFinalizeBlock
		err = s.db.View(func(tx *bolt.Tx) error {
			b := tx.Bucket(bucket)
			if b == nil {
				return errStore
			}
			record := b.Get(heightKey(r.Height))
			if len(record) < 4 {
				return errStore
			}
			n := int(le.Uint32(record))
			if n <= 0 || n >= len(record)-4 {
				return errStore
			}
			if !bytes.Equal(raw, record[4:4+n]) {
				return errConflict
			}
			if response.Unmarshal(bytes.Clone(record[4+n:])) != nil || len(response.AppHash) != 32 {
				return errStore
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return &response, nil
	}
	current := s.durable
	if s.pending != nil {
		current = *s.pending
	}
	if current.state.height == r.Height {
		raw, err := r.Marshal()
		if err != nil || !bytes.Equal(raw, current.request) {
			return nil, errConflict
		}
	} else {
		if s.pending != nil {
			return nil, utxo.ErrHeight
		}
		next, err := s.execute(current, r)
		if err != nil {
			return nil, err
		}
		s.pending = &next
		current = next
	}
	var response abci.ResponseFinalizeBlock
	if err := response.Unmarshal(current.response); err != nil {
		return nil, err
	}
	return &response, nil
}

func (s *Store) Commit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	if s.durable.state == nil {
		return utxo.ErrUninitialized
	}
	if s.pending == nil {
		return nil
	}
	return s.persist(*s.pending)
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failure = bolt.ErrDatabaseNotOpen
	s.pending = nil
	return s.db.Close()
}
