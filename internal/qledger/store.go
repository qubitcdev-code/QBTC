package qledger

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

var journal = []byte("QNR2/journal/1")
var errStore = errors.New("inconsistent QNR2 store")

type checkpoint struct {
	state       State
	root, chain utxo.Hash
	// record allocates this slice independently of the database and
	// caller. Keep exactly the most recent row for byte-for-byte pinning.
	row []byte
}

// Store publishes a new checkpoint only after the durable write succeeds.
// The host must authenticate the decided blocks and pin the trusted tip.
type Store struct {
	mu          sync.Mutex
	db          *bolt.DB
	manifest    []byte
	pin         utxo.Hash
	base        int64
	certificate []byte
	tip         checkpoint
	failure     error
	hook        func(string) error // private commit-cut tests
}

// Height keys sort in replay order. Record values are local storage, not
// consensus serialization: root || chain digest || exact execution inputs.
func heightKey(h int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(h)) }

func record(parent, root utxo.Hash, h int64, inputs []byte) ([]byte, utxo.Hash) {
	chain := digest("journal", parent[:], heightKey(h), root[:], inputs)
	data := make([]byte, 0, 64+len(inputs))
	data = append(data, root[:]...)
	data = append(data, chain[:]...)
	return append(data, inputs...), chain
}

type blockHeader struct {
	Hash    utxo.Hash
	Seconds int64
	Nanos   uint32
}

func encodeBlock(b Block) ([]byte, error) {
	if len(b.Transactions) > utxo.MaxBlockInputs || (b.Height == 1 && len(b.Votes) != 0) || (b.Height > 1 && len(b.Votes) != 4) {
		return nil, errInvalid
	}
	var buf bytes.Buffer
	if err := binary.Write(&buf, le, blockHeader{b.Hash, b.Time.Unix(), uint32(b.Time.Nanosecond())}); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, le, b.Votes); err != nil {
		return nil, err
	}
	remaining := utxo.MaxBlockTxBytes
	for _, raw := range b.Transactions {
		if len(raw) == 0 || len(raw) > remaining {
			return nil, utxo.ErrBlockLimit
		}
		remaining -= len(raw)
		buf.Write(le.AppendUint32(nil, uint32(len(raw))))
		buf.Write(raw)
	}
	return buf.Bytes(), nil
}

func decodeBlock(h int64, data []byte) (Block, error) {
	buf := bytes.NewBuffer(data)
	var header blockHeader
	if binary.Read(buf, le, &header) != nil || header.Nanos >= 1e9 {
		return Block{}, errStore
	}
	b := Block{Height: h, Hash: header.Hash, Time: time.Unix(header.Seconds, int64(header.Nanos)).UTC()}
	if h > 1 {
		b.Votes = make([]issuance.Vote, 4)
		if binary.Read(buf, le, b.Votes) != nil {
			return Block{}, errStore
		}
	}
	remaining := utxo.MaxBlockTxBytes
	for buf.Len() > 0 {
		if buf.Len() < 4 || len(b.Transactions) >= utxo.MaxBlockInputs {
			return Block{}, errStore
		}
		n := le.Uint32(buf.Next(4))
		if n == 0 || n > uint32(remaining) || int(n) > buf.Len() {
			return Block{}, errStore
		}
		b.Transactions = append(b.Transactions, buf.Next(int(n)))
		remaining -= int(n)
	}
	return b, nil
}

func seed(tx *bolt.Tx, g State) (checkpoint, error) {
	if err := qtree.InitPaths(tx); err != nil {
		return checkpoint{}, err
	}
	root, err := qtree.Apply(tx, g.changes)
	if err != nil {
		return checkpoint{}, err
	}
	g.changes = nil
	data, chain := record(utxo.Hash{}, root, 0, g.network[:])
	bucket, err := tx.CreateBucket(journal)
	if err != nil {
		return checkpoint{}, err
	}
	return checkpoint{g, root, chain, data}, bucket.Put(heightKey(0), data)
}

// Publish a fully initialized database without replacing another file.
func create(path string, g State) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".qnr2-init-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return err
	}
	db, err := bolt.Open(f.Name(), 0600, nil)
	if err != nil {
		return err
	}
	err = db.Update(func(tx *bolt.Tx) error { _, err := seed(tx, g); return err })
	closeErr := db.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(f.Name(), path)
}

func checkNetwork(tx *bolt.Tx, network utxo.Hash) error {
	b := tx.Bucket(journal)
	if b == nil {
		return errStore
	}
	initial := b.Get(heightKey(0))
	if len(initial) != 96 || !bytes.Equal(initial[64:], network[:]) {
		return errStore
	}
	return nil
}

// Open never initializes an existing file. Recovery replays the complete
// journal from the supplied manifest and independently audits the live tree.
func Open(path string, manifest []byte) (*Store, error) {
	return openStore(path, manifest, utxo.Hash{})
}

// Both bbolt opens must refer to the existing file we inspected. In
// particular, the second open must never create a new database if a
// restored candidate disappears after its read-only check.
func existingFile(expected os.FileInfo) func(string, int, os.FileMode) (*os.File, error) {
	return func(path string, flags int, mode os.FileMode) (*os.File, error) {
		f, err := os.OpenFile(path, flags&^os.O_CREATE, mode)
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || !os.SameFile(info, expected) {
			f.Close()
			return nil, errStore
		}
		return f, nil
	}
}

func openStore(path string, manifest []byte, pin utxo.Hash) (*Store, error) {
	g, err := New(manifest)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		if pin != (utxo.Hash{}) {
			return nil, err
		}
		if err := create(path, *g); err != nil {
			return nil, err
		}
		st, err = os.Lstat(path)
		if err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case !st.Mode().IsRegular() || st.Size() == 0:
		return nil, errStore
	default:
		ro, err := bolt.Open(path, 0600, &bolt.Options{ReadOnly: true, Timeout: time.Second, OpenFile: existingFile(st)})
		if err != nil {
			return nil, err
		}
		err = ro.View(func(tx *bolt.Tx) error {
			if err := verifyProfile(tx, pin); err != nil {
				return err
			}
			return checkNetwork(tx, g.network)
		})
		closeErr := ro.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second, OpenFile: existingFile(st)})
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, manifest: bytes.Clone(manifest), pin: pin}
	s.tip, err = s.recover(*g, nil)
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

func (s *Store) recover(g State, export *snapshotExport) (checkpoint, error) {
	dir, err := os.MkdirTemp("", "qnr2-replay-*")
	if err != nil {
		return checkpoint{}, err
	}
	defer os.RemoveAll(dir)
	// Only the disposable reconstruction skips fsync.
	scratch, err := bolt.Open(filepath.Join(dir, "tree.db"), 0600, &bolt.Options{NoSync: true})
	if err != nil {
		return checkpoint{}, err
	}
	defer scratch.Close()
	var c checkpoint
	err = s.db.View(func(tx *bolt.Tx) error {
		if err := checkNetwork(tx, g.network); err != nil {
			return err
		}
		b := tx.Bucket(journal)
		cursor := b.Cursor()
		key, initial := cursor.First()
		if !bytes.Equal(key, heightKey(0)) {
			return errStore
		}
		if s.pin == (utxo.Hash{}) {
			if err := verifyProfile(tx, s.pin); err != nil {
				return err
			}
			if err := scratch.Update(func(tmp *bolt.Tx) error {
				var err error
				c, err = seed(tmp, g)
				return err
			}); err != nil {
				return err
			}
			if !bytes.Equal(initial, c.row) {
				return errStore
			}
		} else {
			snap, err := storedSnapshot(tx, s.manifest, s.pin, g)
			if err != nil {
				return err
			}
			zero, err := snap.rebuild(scratch, g)
			if err != nil {
				return err
			}
			c = snap.base
			k, v := cursor.Next()
			idx := tx.Bucket(decisions)
			if !bytes.Equal(initial, zero.row) || !bytes.Equal(k, heightKey(c.state.height)) ||
				!bytes.Equal(v, c.row) || idx == nil || !bytes.Equal(idx.Get(k), snap.decision) {
				return errStore
			}
			s.base, s.certificate = c.state.height, bytes.Clone(snap.certificate)
			if export != nil && export.height == s.base {
				if err := scratch.View(func(tmp *bolt.Tx) error {
					return export.capture(tx, tmp, s.manifest, c, snap.parent)
				}); err != nil {
					return err
				}
			}
		}
		for k, v := cursor.Next(); k != nil; k, v = cursor.Next() {
			h := c.state.height + 1
			if h < 1 || !bytes.Equal(k, heightKey(h)) || len(v) < 64 {
				return errStore
			}
			block, err := decodeBlock(h, v[64:])
			if err != nil {
				return err
			}
			if s.base > 0 && h == s.base+1 && matchSuccessor(s.certificate, block) != nil {
				return errSnapshot
			}
			if export != nil && h == export.height+1 && matchSuccessor(export.certificate, block) != nil {
				return errSnapshot
			}
			err = scratch.Update(func(tmp *bolt.Tx) error {
				st, changes, err := c.state.execute(tmp, block)
				if err != nil {
					return err
				}
				root, err := qtree.Apply(tmp, changes)
				if err != nil {
					return err
				}
				data, chain := record(c.chain, root, h, v[64:])
				if !bytes.Equal(v, data) {
					return errStore
				}
				st.changes = nil
				parent := c.chain
				c = checkpoint{st, root, chain, data}
				if export != nil && export.height == h {
					return export.capture(tx, tmp, s.manifest, c, parent)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		if s.base > 0 || export != nil {
			if err := validateIndex(tx, s.base, c.state.height); err != nil {
				return err
			}
		}
		root, err := qtree.Audit(tx)
		if err != nil || root != c.root {
			return errStore
		}
		return c.state.auditFull(tx)
	})
	return c, err
}

func (s *Store) Audit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	g, err := New(s.manifest)
	if err != nil {
		return err
	}
	return s.audit(*g, nil)
}

func (s *Store) audit(g State, export *snapshotExport) error {
	c, err := s.recover(g, export)
	if err != nil {
		return err
	}
	if c.root != s.tip.root || c.chain != s.tip.chain || !bytes.Equal(c.row, s.tip.row) {
		return errStore
	}
	return nil
}

// Tip returns the last published snapshot. After a commit error, reopen
// the store before making decisions about durable state.
func (s *Store) Tip() (State, utxo.Hash) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tip.state, s.tip.root
}

func (s *Store) pinned(tx *bolt.Tx) error {
	root, err := qtree.Root(tx)
	if err != nil || root != s.tip.root {
		return errStore
	}
	b := tx.Bucket(journal)
	if b == nil {
		return errStore
	}
	key, raw := b.Cursor().Last()
	if !bytes.Equal(key, heightKey(s.tip.state.height)) || len(raw) < 64 || !bytes.Equal(raw, s.tip.row) {
		return errStore
	}
	return nil
}

func (s *Store) Lookup(p utxo.Outpoint) (Coin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return Coin{}, s.failure
	}
	var coin Coin
	err := s.db.View(func(tx *bolt.Tx) error {
		if err := s.pinned(tx); err != nil {
			return err
		}
		raw, err := qtree.Get(tx, coinKey(p))
		if err != nil {
			return err
		}
		if raw == nil {
			return utxo.ErrInput
		}
		coin, err = decodeCoin(raw)
		return err
	})
	return coin, err
}

func (s *Store) cut(stage string) error {
	if s.hook != nil {
		return s.hook(stage)
	}
	return nil
}

func (s *Store) Apply(b Block) (utxo.Hash, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return utxo.Hash{}, s.failure
	}
	h := s.tip.state.height
	if s.base > 0 && b.Height > h {
		// A restored database must also persist ABCI decision identities.
		return utxo.Hash{}, errSnapshot
	}
	if b.Height < 1 || (b.Height != h && b.Height != h+1) {
		return utxo.Hash{}, utxo.ErrHeight
	}
	inputs, err := encodeBlock(b)
	if err != nil {
		return utxo.Hash{}, err
	}
	if b.Height == h {
		err = s.db.View(func(tx *bolt.Tx) error {
			if err := s.pinned(tx); err != nil {
				return err
			}
			if !bytes.Equal(tx.Bucket(journal).Get(heightKey(h))[64:], inputs) {
				return utxo.ErrConflictingBlock
			}
			return nil
		})
		if err != nil {
			return utxo.Hash{}, err
		}
		return s.tip.root, nil
	}
	var next checkpoint
	var committing bool
	err = s.db.Update(func(tx *bolt.Tx) error {
		if err := s.pinned(tx); err != nil {
			return err
		}
		st, changes, err := s.tip.state.execute(tx, b)
		if err != nil {
			return err
		}
		if err := s.cut("executed"); err != nil {
			return err
		}
		root, err := qtree.Apply(tx, changes)
		if err != nil {
			return err
		}
		data, chain := record(s.tip.chain, root, b.Height, inputs)
		if err := tx.Bucket(journal).Put(heightKey(b.Height), data); err != nil {
			return err
		}
		if err := s.cut("staged"); err != nil {
			return err
		}
		st.changes = nil
		next = checkpoint{st, root, chain, data}
		committing = true
		return nil
	})
	if err == nil {
		err = s.cut("committed")
	}
	if err != nil {
		if committing {
			s.failure = err
		}
		return utxo.Hash{}, err
	}
	s.tip = next
	return next.root, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failure = bolt.ErrDatabaseNotOpen
	return s.db.Close()
}
