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

var errStore = errors.New("inconsistent QNR2 store")

type checkpoint struct {
	state       State
	root, chain utxo.Hash
	// Own this slice independently of the database and caller. Keep
	// exactly the most recent row for byte-for-byte pinning.
	row []byte
	// A packed store also pins the exact encoded tip. Genesis is plain.
	encoded []byte
}

// Store publishes a new checkpoint only after the durable write succeeds.
// The host must authenticate the decided blocks and pin the trusted tip.
type Store struct {
	mu           sync.RWMutex
	db           *bolt.DB
	manifest     []byte
	pin          utxo.Hash
	base         int64
	certificate  []byte
	tip          checkpoint
	failure      error
	hasDecisions bool
	packed       bool
	byHeight     bool
	hook         func(string) error // private commit and recovery cut tests
}

type openMode uint8

const (
	openOrCreate openMode = iota
	createResident
	createPacked
	createPackedResident
	createHeightJournal
	requireReplica
)

func (m openMode) resident() bool {
	return m == createResident || m == createPackedResident || m == createHeightJournal
}
func (m openMode) packed() bool {
	return m == createPacked || m == createPackedResident || m == createHeightJournal
}
func (m openMode) exclusive() bool { return m.resident() || m.packed() }

// Height keys sort in replay order. Record values are local storage, not
// consensus serialization: root || chain digest || exact execution inputs.
func heightKey(h int64) []byte { return binary.BigEndian.AppendUint64(nil, uint64(h)) }

func journalChain(parent, root utxo.Hash, h int64, inputs []byte) utxo.Hash {
	return digest("journal", parent[:], heightKey(h), root[:], inputs)
}

func record(parent, root utxo.Hash, h int64, inputs []byte) ([]byte, utxo.Hash) {
	row := make([]byte, 64+len(inputs))
	copy(row[64:], inputs)
	return row, sealRecord(row, parent, root, h)
}

// Only fill the reserved prefix of a privately owned row.
func sealRecord(row []byte, parent, root utxo.Hash, h int64) utxo.Hash {
	chain := journalChain(parent, root, h, row[64:])
	copy(row[:32], root[:])
	copy(row[32:64], chain[:])
	return chain
}

type blockHeader struct {
	Hash    utxo.Hash
	Seconds int64
	Nanos   uint32
}

func encodeBlock(b Block) ([]byte, error) {
	row, err := encodeBlockRow(b)
	if err != nil {
		return nil, err
	}
	return row[64:], nil
}

// Bound the complete payload before allocating it. The preview can fill
// the root and chain after execution without copying the inputs again.
func encodeBlockRow(b Block) ([]byte, error) {
	if b.Height < 1 || len(b.Transactions) > utxo.MaxBlockInputs || (b.Height == 1 && len(b.Votes) != 0) || (b.Height > 1 && len(b.Votes) != 4) {
		return nil, errInvalid
	}
	remaining := utxo.MaxBlockTxBytes
	for _, raw := range b.Transactions {
		if len(raw) == 0 || len(raw) > remaining {
			return nil, utxo.ErrBlockLimit
		}
		remaining -= len(raw)
	}
	header := blockHeader{b.Hash, b.Time.Unix(), uint32(b.Time.Nanosecond())}
	size := binary.Size(header) + binary.Size(b.Votes) + 4*len(b.Transactions) + (utxo.MaxBlockTxBytes - remaining)
	row, err := binary.Append(make([]byte, 64, 64+size), le, header)
	if err != nil {
		return nil, err
	}
	row, err = binary.Append(row, le, b.Votes)
	if err != nil {
		return nil, err
	}
	for _, raw := range b.Transactions {
		row = le.AppendUint32(row, uint32(len(raw)))
		row = append(row, raw...)
	}
	return row, nil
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

func genesisCheckpoint(g State, root utxo.Hash) checkpoint {
	g.changes = nil
	data, chain := record(utxo.Hash{}, root, 0, g.network[:])
	return checkpoint{state: g, root: root, chain: chain, row: data}
}

func seed(tx *bolt.Tx, g State, resident bool, name []byte) (checkpoint, error) {
	if resident {
		index, err := qtree.InitResident(tx)
		if err != nil {
			return checkpoint{}, err
		}
		g.index = index
	} else if err := qtree.InitPaths(tx); err != nil {
		return checkpoint{}, err
	}
	root, err := g.index.Apply(tx, g.changes)
	if err != nil {
		return checkpoint{}, err
	}
	c := genesisCheckpoint(g, root)
	bucket, err := tx.CreateBucket(name)
	if err != nil {
		return checkpoint{}, err
	}
	return c, bucket.Put(heightKey(0), c.row)
}

// Publish a fully initialized database without replacing another file.
func create(path string, g State, mode openMode) error {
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
	name := journal
	if mode == createHeightJournal {
		name = heightJournal
	} else if mode.packed() {
		name = packedJournal
	}
	err = db.Update(func(tx *bolt.Tx) error { _, err := seed(tx, g, mode.resident(), name); return err })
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
	b, err := journalFor(tx)
	if err != nil {
		return err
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
	return openStore(path, manifest, utxo.Hash{}, openOrCreate)
}

// OpenReplica requires an existing application, including the complete
// ABCI decision index. A restored replica also requires its snapshot pin.
// Ordinary replay stores have no decision index and cannot pass this check.
func OpenReplica(path string, manifest []byte, pin utxo.Hash) (*Store, error) {
	return openStore(path, manifest, pin, requireReplica)
}

// CreateResident requires a new database. Only the authenticated tree's
// derived nodes live in memory. Reopen with Open, which detects the layout.
// Memory use grows with the permanent ID set, even with bounded live coins.
func CreateResident(path string, manifest []byte) (*Store, error) {
	return openStore(path, manifest, utxo.Hash{}, createResident)
}

// CreatePacked selects a lossless per-block journal for a new database.
// The tree index can independently be resident or disk-backed.
func CreatePacked(path string, manifest []byte, resident bool) (*Store, error) {
	mode := createPacked
	if resident {
		mode = createPackedResident
	}
	return openStore(path, manifest, utxo.Hash{}, mode)
}

// CreateHeightJournal requires a new database and selects a resident
// index with each packed block in its own bucket. Reopen with Open.
func CreateHeightJournal(path string, manifest []byte) (*Store, error) {
	return openStore(path, manifest, utxo.Hash{}, createHeightJournal)
}

// PackedJournal reports whether the store uses packed block envelopes.
func (s *Store) PackedJournal() bool { return s.packed }

// HeightJournal reports whether positive heights have separate buckets.
func (s *Store) HeightJournal() bool { return s.byHeight }

// ResidentIndex reports the selected storage mode of the open store.
func (s *Store) ResidentIndex() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tip.state.index != nil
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

func openStore(path string, manifest []byte, pin utxo.Hash, mode openMode) (*Store, error) {
	g, err := New(manifest)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		if pin != (utxo.Hash{}) || mode == requireReplica {
			return nil, err
		}
		if err := create(path, *g, mode); err != nil {
			return nil, err
		}
		st, err = os.Lstat(path)
		if err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case mode.exclusive():
		return nil, os.ErrExist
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
	var index *qtree.Resident
	err = db.View(func(tx *bolt.Tx) error {
		j, err := journalFor(tx)
		if err != nil {
			return err
		}
		s.packed, s.byHeight = j.packed, j.byHeight
		s.hasDecisions = tx.Bucket(decisions) != nil
		if mode == requireReplica && !s.hasDecisions {
			return errStore
		}
		index, err = qtree.LoadResident(tx)
		if err != nil {
			return err
		}
		// Portable imports always use the disk-backed tree. Never
		// silently substitute another profile for a requested creation.
		if (index != nil && pin != (utxo.Hash{})) || (s.byHeight && index == nil) {
			return errStore
		}
		if mode.exclusive() && ((index != nil) != mode.resident() || s.packed != mode.packed() || s.byHeight != (mode == createHeightJournal)) {
			return errStore
		}
		return nil
	})
	if err == nil {
		s.tip, err = s.recover(*g, index, nil)
	}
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

func (s *Store) recover(g State, index *qtree.Resident, export *snapshotExport) (checkpoint, error) {
	if index != nil && s.pin == (utxo.Hash{}) && export == nil {
		return s.replay(g, index, nil, nil)
	}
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
	return s.replay(g, index, export, scratch)
}

// Only a full resident history can use the private memory tree. Disk
// profiles and portable checkpoints keep the original scratch database.
func (s *Store) replay(g State, index *qtree.Resident, export *snapshotExport, scratch *bolt.DB) (checkpoint, error) {
	var memory *qtree.Replay
	if scratch == nil {
		if index == nil || s.pin != (utxo.Hash{}) || export != nil {
			return checkpoint{}, errStore
		}
		memory = qtree.NewReplay()
	}
	var c checkpoint
	err := s.db.View(func(tx *bolt.Tx) error {
		if err := checkNetwork(tx, g.network); err != nil {
			return err
		}
		b, err := journalFor(tx)
		if err != nil || b.packed != s.packed || b.byHeight != s.byHeight {
			return errStore
		}
		cursor := b.Cursor()
		key, initial := cursor.First()
		if !bytes.Equal(key, heightKey(0)) {
			return errStore
		}
		decided, err := decisionCursor(tx, initial, s.hasDecisions || s.pin != (utxo.Hash{}) || export != nil)
		if err != nil {
			return err
		}
		if s.pin == (utxo.Hash{}) {
			if err := verifyProfile(tx, s.pin); err != nil {
				return err
			}
			if memory != nil {
				root, err := memory.Apply(g.changes)
				if err != nil {
					return err
				}
				c = genesisCheckpoint(g, root)
			} else if err := scratch.Update(func(tmp *bolt.Tx) error {
				var err error
				c, err = seed(tmp, g, index != nil, journal)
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
			if err := nextDecision(decided, k, v); err != nil {
				return err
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
		scan := replayScan{rows: b, journal: cursor, decisions: decided}
		walk := scan.walk
		if memory != nil {
			walk = scan.readAhead
		}
		var lastRow []byte
		err = walk(c.state.height+1, func(block Block, v []byte) error {
			h := block.Height
			if s.base > 0 && h == s.base+1 && matchSuccessor(s.certificate, block) != nil {
				return errSnapshot
			}
			if export != nil && h == export.height+1 && matchSuccessor(export.certificate, block) != nil {
				return errSnapshot
			}
			if memory != nil {
				st, changes, err := c.state.executeFrom(memory.Get, block)
				if err != nil {
					return err
				}
				root, err := memory.Apply(changes)
				if err != nil {
					return err
				}
				// The decoded inputs are the exact suffix of this row. Check
				// both prefix fields without copying the whole suffix again.
				chain := journalChain(c.chain, root, h, v[64:])
				if !bytes.Equal(v[:32], root[:]) || !bytes.Equal(v[32:64], chain[:]) {
					return errStore
				}
				c = checkpoint{state: st, root: root, chain: chain}
				lastRow = v
				return s.cut("replayed")
			}
			parent := c.chain
			err := scratch.Update(func(tmp *bolt.Tx) error {
				st, changes, err := c.state.execute(tmp, block)
				if err != nil {
					return err
				}
				root, err := c.state.index.Apply(tmp, changes)
				if err != nil {
					return err
				}
				data, chain := record(c.chain, root, h, v[64:])
				if !bytes.Equal(v, data) {
					return errStore
				}
				st.changes = nil
				c = checkpoint{state: st, root: root, chain: chain, row: data}
				return nil
			})
			if err != nil {
				return err
			}
			// Capture only after the scratch transaction has committed
			// and its node index has published the same root.
			if export != nil && export.height == h {
				return scratch.View(func(tmp *bolt.Tx) error {
					return export.capture(tx, tmp, s.manifest, c, parent)
				})
			}
			return nil
		})
		if err != nil {
			return err
		}
		if lastRow != nil {
			// A literal or plain row may still refer to the read transaction.
			c.row = bytes.Clone(lastRow)
		}
		if b.packed && c.state.height > 0 {
			last, err := b.last(cursor, c.state.height)
			if err != nil {
				return err
			}
			c.encoded = bytes.Clone(last)
		}
		if decided != nil {
			if extra, _ := decided.Next(); extra != nil {
				return errStore
			}
		}
		// The replay used a separate tree. Audit the durable records
		// against the original index and carry only that index forward.
		c.state.index = index
		root, err := index.Audit(tx)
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
	c, err := s.recover(g, s.tip.state.index, export)
	if err != nil {
		return err
	}
	if c.root != s.tip.root || c.chain != s.tip.chain || !bytes.Equal(c.row, s.tip.row) || !bytes.Equal(c.encoded, s.tip.encoded) {
		return errStore
	}
	return nil
}

// Tip returns the last published snapshot. After a commit error, reopen
// the store before making decisions about durable state.
func (s *Store) Tip() (State, utxo.Hash) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.tip.state
	st.index = nil
	return st, s.tip.root
}

func (s *Store) pinned(tx *bolt.Tx) error {
	if s.hasDecisions != (tx.Bucket(decisions) != nil) {
		return errStore
	}
	root, err := s.tip.state.index.Root(tx)
	if err != nil || root != s.tip.root {
		return errStore
	}
	b, err := journalFor(tx)
	if err != nil || b.packed != s.packed || b.byHeight != s.byHeight {
		return errStore
	}
	raw, err := b.last(b.Cursor(), s.tip.state.height)
	if err != nil || !bytes.Equal(raw, s.tip.diskRow()) {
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
		raw, err := s.tip.state.index.Get(tx, coinKey(p))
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
	if s.hasDecisions && b.Height > h {
		// An application height includes its ABCI identity. Only Commit
		// can publish both records atomically.
		return utxo.Hash{}, errStore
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
			if !bytes.Equal(s.tip.row[64:], inputs) {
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
		root, err := s.tip.state.index.Apply(tx, changes)
		if err != nil {
			return err
		}
		data, chain := record(s.tip.chain, root, b.Height, inputs)
		st.changes = nil
		next = checkpoint{state: st, root: root, chain: chain, row: data}
		if err := next.writeJournal(tx); err != nil {
			return err
		}
		if err := s.cut("staged"); err != nil {
			return err
		}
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
	s.tip.state.index = nil
	return s.db.Close()
}
