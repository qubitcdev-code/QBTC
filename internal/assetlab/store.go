package assetlab

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

// Schema is shared with the experimental application version.
const Schema = 14401

// Info describes the last durable QAL1 block. All valid operations have the
// same success result, so the count reconstructs the complete ordered list.
type Info struct {
	Initialized                       bool
	Height                            uint64
	AppHash, LastBlockHash, BatchHash utxo.Hash
	TransactionCount                  uint32
}

type checkpoint struct {
	info  Info
	state *State
}

func (c checkpoint) result() utxo.BlockResult {
	return utxo.BlockResult{AppHash: c.info.AppHash, TransactionCount: c.info.TransactionCount}
}

// Store serializes access to one experimental ledger. Pending execution is
// never exposed to readers and is discarded on close.
type Store struct {
	mu      sync.Mutex
	db      *bolt.DB
	origin  utxo.Hash
	durable checkpoint
	pending *checkpoint
	failure error
}

// Open binds even an uninitialized store to one network and allocation list.
func Open(path string, network utxo.Hash, allocations []utxo.Output) (*Store, error) {
	genesis, err := New(network, allocations)
	if err != nil {
		return nil, err
	}
	s := &Store{origin: genesis.AppHash()}
	stat, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		if err := createStore(path, s.origin); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case !stat.Mode().IsRegular() || stat.Size() == 0:
		return nil, errStorage
	default:
		// Never open foreign databases for writing, even for bbolt maintenance.
		db, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
		if err != nil {
			return nil, err
		}
		_, err = loadStore(db, genesis)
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
	// Recheck after acquiring the exclusive lock. Flush any recovered metadata
	// and the directory entry before exposing the last durable commitment.
	s.durable, err = loadStore(db, genesis)
	if err == nil {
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

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = nil
	s.failure = bolt.ErrDatabaseNotOpen
	return s.db.Close()
}

// InitChain initializes once, allowing a repeated handshake only at height zero.
func (s *Store) InitChain(network utxo.Hash, allocations []utxo.Output) (utxo.Hash, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return utxo.Hash{}, s.failure
	}
	genesis, err := New(network, allocations)
	if err != nil || genesis.AppHash() != s.origin {
		return utxo.Hash{}, utxo.ErrGenesis
	}
	if s.durable.info.Height != 0 || s.pending != nil {
		return utxo.Hash{}, utxo.ErrHeight
	}
	if !s.durable.info.Initialized {
		if err := s.persist(checkpoint{Info{Initialized: true, AppHash: s.origin}, genesis}); err != nil {
			return utxo.Hash{}, err
		}
	}
	return s.origin, nil
}

func (s *Store) Info() (Info, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return Info{}, s.failure
	}
	return s.durable.info, nil
}

// Snapshot returns a private copy of the durable state.
func (s *Store) Snapshot() (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return nil, s.failure
	}
	if !s.durable.info.Initialized {
		return nil, utxo.ErrUninitialized
	}
	copy := *s.durable.state
	copy.Assets = maps.Clone(copy.Assets)
	copy.Outputs = maps.Clone(copy.Outputs)
	return &copy, nil
}

func batchHash(txs [][]byte) (utxo.Hash, error) {
	if len(txs) > utxo.MaxBlockInputs {
		return utxo.Hash{}, utxo.ErrBlockLimit
	}
	var raw []byte
	remaining := utxo.MaxBlockTxBytes
	for _, tx := range txs {
		if len(tx) > remaining {
			return utxo.Hash{}, utxo.ErrBlockLimit
		}
		remaining -= len(tx)
		raw = binary.LittleEndian.AppendUint32(raw, uint32(len(tx)))
		raw = append(raw, tx...)
	}
	return hash("batch", raw), nil
}

// Finalize stages a block, or returns the previously computed result for
// exactly the same pending or durable block. It never replaces a pending block.
func (s *Store) Finalize(block utxo.Block) (utxo.BlockResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return utxo.BlockResult{}, s.failure
	}
	if !s.durable.info.Initialized {
		return utxo.BlockResult{}, utxo.ErrUninitialized
	}
	if block.Height == 0 {
		return utxo.BlockResult{}, utxo.ErrHeight
	}
	digest, err := batchHash(block.Transactions)
	if err != nil {
		return utxo.BlockResult{}, err
	}
	current := s.durable
	if s.pending != nil {
		current = *s.pending
	}
	if current.info.Height == block.Height {
		if current.info.LastBlockHash != block.Hash || current.info.BatchHash != digest || current.info.TransactionCount != uint32(len(block.Transactions)) {
			return utxo.BlockResult{}, errors.New("conflicting QAL1 replay")
		}
		return current.result(), nil
	}
	if s.pending != nil {
		return utxo.BlockResult{}, utxo.ErrHeight
	}
	// ApplyBlock clones both maps before modifying its candidate.
	next := *current.state
	if err := next.ApplyBlock(block.Height, block.Transactions); err != nil {
		return utxo.BlockResult{}, err
	}
	s.pending = &checkpoint{Info{Initialized: true, Height: block.Height, AppHash: next.AppHash(), LastBlockHash: block.Hash,
		BatchHash: digest, TransactionCount: uint32(len(block.Transactions))}, &next}
	return s.pending.result(), nil
}

// Commit acknowledges only durable state. Repeating it after a successful
// commit or an exact replay has no effect.
func (s *Store) Commit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	if !s.durable.info.Initialized {
		return utxo.ErrUninitialized
	}
	if s.pending == nil {
		return nil
	}
	return s.persist(*s.pending)
}

func (s *Store) persist(next checkpoint) error {
	raw := encodeCheckpoint(s.origin, next)
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(storeBucket).Put(recordKey, raw)
	}); err != nil {
		// A failing sync may have published either version. Reopen to resolve it.
		s.failure = fmt.Errorf("%w: %w", utxo.ErrCommitUncertain, err)
		return s.failure
	}
	s.durable = next
	s.pending = nil
	return nil
}
