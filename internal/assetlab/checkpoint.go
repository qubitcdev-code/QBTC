package assetlab

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

var (
	// v2 treats a missing ledger bucket as a fresh database. Reserve that
	// bucket but use a distinct checkpoint key so v2 refuses this store.
	storeBucket = []byte("qbtc-utxo")
	recordKey   = []byte("qal1-checkpoint")
	errStorage  = errors.New("invalid QAL1 database")
)

// Create a complete, identifiable empty database before publishing its name.
// An unrelated empty bbolt database must never be adopted as a lab home.
func createStore(path string, origin utxo.Hash) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".qal1-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return err
	}
	db, err := bolt.Open(file.Name(), 0600, nil)
	if err != nil {
		return err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket(storeBucket)
		if err != nil {
			return err
		}
		return b.Put(recordKey, encodeCheckpoint(origin, checkpoint{}))
	})
	closeErr := db.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(file.Name(), path)
}

func loadStore(db *bolt.DB, genesis *State) (checkpoint, error) {
	var c checkpoint
	err := db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(storeBucket)
		if b == nil {
			return errStorage
		}
		k, v := b.Cursor().First()
		if !bytes.Equal(k, recordKey) || v == nil {
			return errStorage
		}
		if k, _ := b.Cursor().Last(); !bytes.Equal(k, recordKey) {
			return errStorage
		}
		if err := tx.ForEach(func(name []byte, _ *bolt.Bucket) error {
			if !bytes.Equal(name, storeBucket) {
				return errStorage
			}
			return nil
		}); err != nil {
			return err
		}
		var err error
		c, err = decodeCheckpoint(v, genesis)
		return err
	})
	return c, err
}

// The disk checksum covers replay metadata as well as the consensus state.
// The initial hash binds the complete ordered genesis even after all its
// outputs have been spent.
type diskHeader struct {
	Schema                uint32
	Origin                utxo.Hash
	Initialized           uint8
	Supply                [16]byte
	AppHash, Block, Batch utxo.Hash
	Count                 uint32
}

func encodeCheckpoint(origin utxo.Hash, c checkpoint) []byte {
	header := diskHeader{Schema: Schema, Origin: origin}
	if c.info.Initialized {
		header.Initialized = 1
		header.Supply = [16]byte(appendAmount(nil, c.state.GenesisSupply))
		header.AppHash = c.info.AppHash
		header.Block = c.info.LastBlockHash
		header.Batch = c.info.BatchHash
		header.Count = c.info.TransactionCount
	}
	raw, err := binary.Append(nil, binary.LittleEndian, header)
	if err != nil {
		panic(err)
	}
	if c.info.Initialized {
		raw = append(raw, c.state.canonical()...)
	}
	sum := hash("checkpoint", raw)
	return append(raw, sum[:]...)
}

func decodeCheckpoint(raw []byte, genesis *State) (checkpoint, error) {
	var h diskHeader
	if len(raw) < binary.Size(h)+32 {
		return checkpoint{}, errStorage
	}
	payload := raw[:len(raw)-32]
	if hash("checkpoint", payload) != utxo.Hash(raw[len(payload):]) {
		return checkpoint{}, errStorage
	}
	n, err := binary.Decode(payload, binary.LittleEndian, &h)
	if err != nil || h.Schema != Schema {
		return checkpoint{}, errStorage
	}
	if h.Origin != genesis.AppHash() {
		return checkpoint{}, utxo.ErrGenesis
	}
	if h.Initialized == 0 {
		if len(payload) != n || h != (diskHeader{Schema: Schema, Origin: h.Origin}) {
			return checkpoint{}, errStorage
		}
		return checkpoint{}, nil
	}
	if h.Initialized != 1 || h.Count > utxo.MaxBlockInputs {
		return checkpoint{}, errStorage
	}
	state, err := decodeState(payload[n:])
	if err != nil {
		return checkpoint{}, err
	}
	state.GenesisSupply, err = readAmount(h.Supply[:])
	if err != nil || state.Network != genesis.Network || state.GenesisSupply != genesis.GenesisSupply ||
		state.Validate() != nil || state.AppHash() != h.AppHash || hash("state", payload[n:]) != h.AppHash {
		return checkpoint{}, errStorage
	}
	if state.Height == 0 {
		if h.AppHash != h.Origin || h.Block != (utxo.Hash{}) || h.Batch != (utxo.Hash{}) || h.Count != 0 {
			return checkpoint{}, errStorage
		}
	} else if (h.Count == 0) != (h.Batch == hash("batch", nil)) {
		return checkpoint{}, errStorage
	}
	return checkpoint{Info{Initialized: true, Height: state.Height, AppHash: h.AppHash, LastBlockHash: h.Block,
		BatchHash: h.Batch, TransactionCount: h.Count}, state}, nil
}

// Decode only after bounding each record count by the remaining bytes.
// The caller checks the re-encoded commitment, including canonical order.
func decodeState(raw []byte) (*State, error) {
	if len(raw) < 60 {
		return nil, errStorage
	}
	s := &State{Network: utxo.Hash(raw[:32]), Height: binary.LittleEndian.Uint64(raw[32:]), Assets: make(map[utxo.Hash]utxo.Amount), Outputs: make(map[utxo.Outpoint]Output)}
	var err error
	s.Burned, err = readAmount(raw[40:56])
	if err != nil {
		return nil, errStorage
	}
	assets := binary.LittleEndian.Uint32(raw[56:])
	raw = raw[60:]
	if uint64(assets)*48+4 > uint64(len(raw)) {
		return nil, errStorage
	}
	for range assets {
		value, err := readAmount(raw[32:48])
		if err != nil {
			return nil, errStorage
		}
		s.Assets[utxo.Hash(raw[:32])] = value
		raw = raw[48:]
	}
	outputs := binary.LittleEndian.Uint32(raw)
	raw = raw[4:]
	if uint64(outputs)*116 != uint64(len(raw)) {
		return nil, errStorage
	}
	for range outputs {
		amount, err := readAmount(raw[100:116])
		if err != nil {
			return nil, errStorage
		}
		s.Outputs[readPoint(raw[:36])] = Output{Asset: utxo.Hash(raw[36:68]), Owner: utxo.Hash(raw[68:100]), Amount: amount}
		raw = raw[116:]
	}
	return s, nil
}
