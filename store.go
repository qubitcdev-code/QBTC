package utxo

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	maxAllocations = 65_535
	storeVersion   = 2
)

var (
	ErrCommitUncertain = errors.New("ledger commit durability is uncertain; reopen the ledger")
	errAlreadyDurable  = errors.New("ledger state is already durable")
	errStorage         = errors.New("invalid ledger database")
	ledgerBucket       = []byte("qbtc-utxo")
	metadataKey        = []byte("state")
)

// Ledger is a single-node ledger backed by a synchronously committed database.
// Operations can run concurrently. A second writer process cannot open the file.
type Ledger struct {
	db     *bolt.DB
	origin State

	mu      sync.RWMutex
	failure error
}

type metadata struct {
	State
	LastDataHash Hash
}

type diskMetadata struct {
	Version          uint8
	NetworkID        Hash
	InitialHash      Hash
	GenesisSupply    [amountSize]byte
	BurnedFees       [amountSize]byte
	Height           uint64
	AppHash          Hash
	LastBlockHash    Hash
	LastDataHash     Hash
	TransactionCount uint32
}

// Open opens the ledger and checks any durable state against genesis. A new
// ledger remains uninitialized until InitChain commits the allocations.
func Open(path string, genesis Genesis) (*Ledger, error) {
	origin, _, err := initialState(genesis)
	if err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	l := &Ledger{db: db, origin: origin}
	if err := db.View(func(tx *bolt.Tx) error {
		store := tx.Bucket(ledgerBucket)
		current, err := l.readMetadata(store)
		if err != nil || !current.Initialized {
			return err
		}
		outputs, err := readOutputs(store)
		if err != nil {
			return err
		}
		total := current.BurnedFees
		for _, output := range outputs {
			total, err = addOutputAmount(total, output)
			if err != nil {
				return fmt.Errorf("%w: UTXO amount", errStorage)
			}
		}
		if total != origin.GenesisSupply || stateHash(current.State, outputs) != current.AppHash {
			return fmt.Errorf("%w: state commitment or supply mismatch", errStorage)
		}
		return nil
	}); err != nil {
		db.Close()
		return nil, err
	}
	// A preceding process may have terminated after writing metadata and
	// before syncing it. Persist the validated view before exposing it again.
	if err := db.Sync(); err != nil {
		db.Close()
		return nil, err
	}
	// Ensure the new file's directory entry can survive a system restart.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		db.Close()
		return nil, err
	}
	err = dir.Sync()
	dir.Close()
	if err != nil {
		db.Close()
		return nil, err
	}
	return l, nil
}

// Close releases the database file and its lock.
func (l *Ledger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.db.Close()
}

// InitChain durably initializes the ledger. Repeating the same initialization
// at height zero returns the stored initial commitment.
func (l *Ledger) InitChain(genesis Genesis) (Hash, error) {
	initial, outputs, err := initialState(genesis)
	if err != nil {
		return Hash{}, err
	}
	if initial != l.origin {
		return Hash{}, ErrGenesis
	}
	err = l.update(func(tx *bolt.Tx) error {
		store := tx.Bucket(ledgerBucket)
		current, err := l.readMetadata(store)
		if err != nil {
			return err
		}
		if current.Initialized {
			if current.Height != 0 {
				return ErrHeight
			}
			return errAlreadyDurable
		}
		store, err = tx.CreateBucket(ledgerBucket)
		if err != nil {
			return err
		}
		if err := writeOutputs(store, outputs); err != nil {
			return err
		}
		return l.writeMetadata(store, metadata{State: initial})
	})
	if err != nil && !errors.Is(err, errAlreadyDurable) {
		return Hash{}, err
	}
	return initial.AppHash, nil
}

// Info reports only durable state. Initialized is false before InitChain.
func (l *Ledger) Info() (State, error) {
	var state State
	err := l.view(func(tx *bolt.Tx) error {
		current, err := l.readMetadata(tx.Bucket(ledgerBucket))
		state = current.State
		return err
	})
	return state, err
}

// Snapshot returns a consistent copy of all live outputs and durable metadata.
func (l *Ledger) Snapshot() (Snapshot, error) {
	var snapshot Snapshot
	err := l.viewInitialized(func(store *bolt.Bucket, state State) error {
		outputs, err := readOutputs(store)
		if err == nil {
			snapshot = Snapshot{State: state, UTXOs: outputs}
		}
		return err
	})
	return snapshot, err
}

// Keep reads behind the write lock until bbolt finishes syncing its meta page.
func (l *Ledger) view(read func(*bolt.Tx) error) error {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.failure != nil {
		return l.failure
	}
	return l.db.View(read)
}

func (l *Ledger) update(write func(*bolt.Tx) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failure != nil {
		return l.failure
	}

	var callbackErr error
	err := l.db.Update(func(tx *bolt.Tx) error {
		callbackErr = write(tx)
		return callbackErr
	})
	if err != nil && callbackErr == nil {
		// A commit error can leave a newer meta page visible in the mapped file.
		// Force a fresh open and validation before serving reads or retries.
		l.failure = fmt.Errorf("%w: %w", ErrCommitUncertain, err)
		return l.failure
	}
	return err
}

func (l *Ledger) viewInitialized(read func(*bolt.Bucket, State) error) error {
	return l.view(func(tx *bolt.Tx) error {
		store := tx.Bucket(ledgerBucket)
		current, err := l.readMetadata(store)
		if err != nil {
			return err
		}
		if !current.Initialized {
			return ErrUninitialized
		}
		return read(store, current.State)
	})
}

func initialState(genesis Genesis) (State, map[Outpoint]Output, error) {
	if len(genesis.Allocations) == 0 || len(genesis.Allocations) > maxAllocations {
		return State{}, nil, ErrGenesis
	}
	state := State{Initialized: true, NetworkID: genesis.NetworkID}
	outputs := make(map[Outpoint]Output, len(genesis.Allocations))
	txID := GenesisTxID(genesis.NetworkID)
	for index, allocation := range genesis.Allocations {
		var err error
		state.GenesisSupply, err = addOutputAmount(state.GenesisSupply, allocation)
		if err != nil {
			return State{}, nil, fmt.Errorf("%w: allocation %d: %w", ErrGenesis, index, err)
		}
		outputs[Outpoint{TxID: txID, Index: uint32(index)}] = allocation
	}
	state.AppHash = stateHash(state, outputs)
	return state, outputs, nil
}

// GenesisTxID returns the transaction ID used for the ordered genesis allocations.
func GenesisTxID(networkID Hash) Hash {
	return taggedHash("QBTC/GENESIS/v2\x00", networkID[:])
}

func (l *Ledger) readMetadata(store *bolt.Bucket) (metadata, error) {
	if store == nil {
		return metadata{}, nil
	}
	var disk diskMetadata
	raw := store.Get(metadataKey)
	if len(raw) > 0 && raw[0] != storeVersion {
		return metadata{}, fmt.Errorf("%w: unsupported ledger schema %d", errStorage, raw[0])
	}
	if len(raw) != binary.Size(disk) {
		return metadata{}, fmt.Errorf("%w: metadata length", errStorage)
	}
	if _, err := binary.Decode(raw, binary.LittleEndian, &disk); err != nil {
		return metadata{}, fmt.Errorf("%w: %w", errStorage, err)
	}
	supply := readAmountLE(disk.GenesisSupply[:])
	burned := readAmountLE(disk.BurnedFees[:])
	if disk.Height > math.MaxInt64 || burned.Cmp(supply) > 0 || disk.TransactionCount > MaxBlockInputs {
		return metadata{}, fmt.Errorf("%w: metadata fields", errStorage)
	}
	if disk.NetworkID != l.origin.NetworkID || supply != l.origin.GenesisSupply ||
		disk.InitialHash != l.origin.AppHash {
		return metadata{}, ErrGenesis
	}
	if disk.Height == 0 && (disk.AppHash != disk.InitialHash || !burned.IsZero() ||
		disk.LastBlockHash != (Hash{}) || disk.LastDataHash != (Hash{}) || disk.TransactionCount != 0) {
		return metadata{}, fmt.Errorf("%w: height-zero metadata", errStorage)
	}
	return metadata{
		State: State{
			Initialized:      true,
			NetworkID:        disk.NetworkID,
			GenesisSupply:    supply,
			BurnedFees:       burned,
			Height:           disk.Height,
			AppHash:          disk.AppHash,
			LastBlockHash:    disk.LastBlockHash,
			TransactionCount: disk.TransactionCount,
		},
		LastDataHash: disk.LastDataHash,
	}, nil
}

func (l *Ledger) writeMetadata(store *bolt.Bucket, current metadata) error {
	disk := diskMetadata{
		Version:          storeVersion,
		NetworkID:        current.NetworkID,
		InitialHash:      l.origin.AppHash,
		GenesisSupply:    [amountSize]byte(current.GenesisSupply.appendLE(nil)),
		BurnedFees:       [amountSize]byte(current.BurnedFees.appendLE(nil)),
		Height:           current.Height,
		AppHash:          current.AppHash,
		LastBlockHash:    current.LastBlockHash,
		LastDataHash:     current.LastDataHash,
		TransactionCount: current.TransactionCount,
	}
	raw, err := binary.Append(nil, binary.LittleEndian, disk)
	if err != nil {
		return err
	}
	return store.Put(metadataKey, raw)
}

func lookupOutput(store *bolt.Bucket, outpoint Outpoint) (Output, bool, error) {
	var key [inputSize]byte
	rawKey := appendOutpoint(key[:0], outpoint)
	raw := store.Get(rawKey)
	if raw == nil && store.Bucket(rawKey) == nil {
		return Output{}, false, nil
	}
	if len(raw) != outputSize {
		return Output{}, false, fmt.Errorf("%w: invalid UTXO record", errStorage)
	}
	return readOutput(raw), true, nil
}

func readOutputs(store *bolt.Bucket) (map[Outpoint]Output, error) {
	outputs := make(map[Outpoint]Output)
	err := store.ForEach(func(key, value []byte) error {
		if len(key) == inputSize && len(value) == outputSize {
			outputs[readOutpoint(key)] = readOutput(value)
			return nil
		}
		if string(key) == string(metadataKey) && value != nil {
			return nil
		}
		return fmt.Errorf("%w: invalid UTXO record", errStorage)
	})
	return outputs, err
}

func writeOutputs(store *bolt.Bucket, changes map[Outpoint]Output) error {
	for outpoint, output := range changes {
		key := appendOutpoint(nil, outpoint)
		if output.Amount.IsZero() {
			if err := store.Delete(key); err != nil {
				return err
			}
		} else {
			if err := store.Put(key, appendOutput(nil, output)); err != nil {
				return err
			}
		}
	}
	return nil
}
