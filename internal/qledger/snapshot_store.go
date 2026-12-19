package qledger

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

// This version identifies the database container, independent of the
// portable payload version. Legacy readers must recognize this profile.
var snapshotBucket = []byte("QNR2/snapshot/1")
var snapshotKey = []byte("portable")

// Read the exact regular file checked before opening, within its format's bound.
func readSnapshotInput(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, errSnapshot
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(info, st) || st.Size() != info.Size() {
		return nil, errSnapshot
	}
	raw := make([]byte, int(info.Size()))
	if _, err = io.ReadFull(f, raw); err != nil {
		return nil, errSnapshot
	}
	var extra [1]byte
	if n, err := f.Read(extra[:]); n != 0 || err != io.EOF {
		return nil, errSnapshot
	}
	return raw, nil
}

func loadSnapshotFile(path string, manifest []byte, pin utxo.Hash, collectCoins bool) (*snapshotData, State, []byte, error) {
	raw, err := readSnapshotInput(path, maxSnapshotSize)
	if err != nil {
		return nil, State{}, nil, err
	}
	genesis, err := New(manifest)
	if err != nil {
		return nil, State{}, nil, err
	}
	s, err := decodeSnapshot(raw, manifest, pin, *genesis, collectCoins)
	return s, *genesis, raw, err
}

// Reconstruct an empty private database in bounded batches. No partial
// tree can become the active state. Derive genesis separately from the
// original manifest so spent genesis coins cannot reappear.
func (s *snapshotData) rebuild(db *bolt.DB, genesis State) (checkpoint, error) {
	var zero checkpoint
	err := db.Update(func(tx *bolt.Tx) error {
		if err := qtree.InitPaths(tx); err != nil {
			return err
		}
		root, err := qtree.Preview(tx, genesis.changes)
		if err != nil {
			return err
		}
		zero.root = root
		zero.row, zero.chain = record(utxo.Hash{}, root, 0, genesis.network[:])
		if s.base.state.height == 1 && zero.chain != s.parent {
			return errSnapshot
		}
		return nil
	})
	if err != nil {
		return checkpoint{}, err
	}
	const batchSize = 4096
	changes := make(map[string][]byte, batchSize)
	flush := func() error {
		if len(changes) == 0 {
			return nil
		}
		err := db.Update(func(tx *bolt.Tx) error {
			_, err := qtree.Apply(tx, changes)
			return err
		})
		clear(changes)
		return err
	}
	err = walkSnapshot(s.leaves, func(k, v []byte) error {
		changes[string(k)] = v
		if len(changes) == batchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return checkpoint{}, err
	}
	if err := flush(); err != nil {
		return checkpoint{}, err
	}
	err = db.View(func(tx *bolt.Tx) error {
		if root, err := qtree.Audit(tx); err != nil || root != s.base.root {
			return errSnapshot
		}
		for key, want := range genesis.changes {
			if key[0] == 'I' {
				if got, err := qtree.Get(tx, []byte(key)); err != nil || !bytes.Equal(got, want) {
					return errSnapshot
				}
			}
		}
		return s.base.state.auditFull(tx)
	})
	return zero, err
}

// Wallet reads and offline inspections require the same full audit.
// Close the scratch database before removing its private directory.
func (s *snapshotData) verifyTree(g State) (err error) {
	dir, err := os.MkdirTemp("", "qnr2-snapshot-*")
	if err != nil {
		return err
	}
	defer func() {
		if cleanup := os.RemoveAll(dir); cleanup != nil {
			err = errors.Join(err, cleanup)
		}
	}()
	db, err := bolt.Open(filepath.Join(dir, "tree.db"), 0600, &bolt.Options{NoSync: true})
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	_, err = s.rebuild(db, g)
	return err
}

// ReadSnapshot checks the portable digest and full tree in a disposable
// reconstruction. It never opens the supplied file as a database.
func ReadSnapshot(path string, manifest []byte, pin utxo.Hash) (*Snapshot, error) {
	s, g, _, err := loadSnapshotFile(path, manifest, pin, true)
	if err != nil {
		return nil, err
	}
	if err := s.verifyTree(g); err != nil {
		return nil, err
	}
	out := s.Snapshot
	return &out, nil
}

// Use an exclusive link so a concurrent creator can never be overwritten.
// A directory sync error leaves a complete candidate with uncertain durability.
func publishSnapshot(path string, build func(string) error) error {
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		return os.ErrExist
	}
	parent := filepath.Dir(path)
	f, err := os.CreateTemp(parent, ".qnr2-snapshot-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return err
	}
	if err := build(f.Name()); err != nil {
		return err
	}
	dir, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := os.Link(f.Name(), path); err != nil {
		return err
	}
	return dir.Sync()
}

func writeSnapshotFile(path string, raw []byte) error {
	return publishSnapshot(path, func(tmp string) error {
		f, err := os.OpenFile(tmp, os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if _, err = f.Write(raw); err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
}

// RestoreSnapshot creates an application database at the signed base.
// It never installs a node home, extends a journal or changes a signer.
func RestoreSnapshot(path string, engineGenesis []byte, file string, pin utxo.Hash) error {
	_, manifest, err := ParseEngineGenesis(engineGenesis)
	if err != nil {
		return err
	}
	s, g, raw, err := loadSnapshotFile(file, manifest, pin, false)
	if err != nil {
		return err
	}
	return publishSnapshot(path, func(tmp string) error {
		db, err := bolt.Open(tmp, 0600, nil)
		if err != nil {
			return err
		}
		zero, err := s.rebuild(db, g)
		if err == nil {
			err = db.Update(func(tx *bolt.Tx) error {
				for _, name := range [][]byte{journal, decisions, snapshotBucket} {
					if _, err := tx.CreateBucket(name); err != nil {
						return err
					}
				}
				k := heightKey(s.base.state.height)
				for _, row := range []struct{ bucket, key, value []byte }{
					{journal, heightKey(0), zero.row},
					{decisions, heightKey(0), zero.root[:]},
					{journal, k, s.base.row},
					{decisions, k, s.decision},
					{snapshotBucket, snapshotKey, raw},
				} {
					if err := tx.Bucket(row.bucket).Put(row.key, row.value); err != nil {
						return err
					}
				}
				return nil
			})
		}
		if err == nil {
			err = db.Sync()
		}
		closeErr := db.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
}

// OpenSnapshot requires an existing restored database and a separately
// trusted SHA-256 of its portable payload. Use the ABCI application to write.
func OpenSnapshot(path string, manifest []byte, pin utxo.Hash) (*Store, error) {
	if pin == (utxo.Hash{}) {
		return nil, errSnapshot
	}
	return openStore(path, manifest, pin, openOrCreate)
}

func OpenSnapshotApplication(path string, engineGenesis []byte, pin utxo.Hash) (*Application, error) {
	if pin == (utxo.Hash{}) {
		return nil, errSnapshot
	}
	return openApplication(path, engineGenesis, pin)
}

// SnapshotSuccessor returns a detached signed header for the base, or nil
// for a normal full-history application.
func (a *Application) SnapshotSuccessor() *types.SignedHeader {
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if a.store.base == 0 {
		return nil
	}
	header, _ := decodeSuccessor(a.store.certificate)
	return header
}

func storedSnapshot(tx *bolt.Tx, manifest []byte, pin utxo.Hash, g State) (*snapshotData, error) {
	b := tx.Bucket(snapshotBucket)
	if b == nil {
		return nil, errSnapshot
	}
	c := b.Cursor()
	k, v := c.First()
	if !bytes.Equal(k, snapshotKey) {
		return nil, errSnapshot
	}
	if k, _ = c.Next(); k != nil {
		return nil, errSnapshot
	}
	return decodeSnapshot(v, manifest, pin, g, false)
}

func verifyProfile(tx *bolt.Tx, pin utxo.Hash) error {
	b := tx.Bucket(snapshotBucket)
	if pin == (utxo.Hash{}) {
		if b != nil {
			return errSnapshot
		}
		return nil
	}
	if b == nil {
		return errSnapshot
	}
	raw := b.Get(snapshotKey)
	if len(raw) == 0 || len(raw) > maxSnapshotSize || sha256.Sum256(raw) != pin {
		return errSnapshot
	}
	return nil
}
