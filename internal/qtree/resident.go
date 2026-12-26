package qtree

import (
	"bytes"
	"weak"

	bolt "go.etcd.io/bbolt"
)

const residentLayout = "resident/1"

// Resident holds the derived nodes of one committed tree. The caller
// serializes writers with readers through the return of DB.Update.
// A nil receiver uses the original disk-backed implementation.
type Resident struct {
	db       *bolt.DB
	root     digest
	index    map[digest]node
	version  int
	creating *bolt.Tx
	applied  weak.Pointer[bolt.Tx]
}

// InitResident selects the resident layout for a new tree. Its two durable
// buckets are deliberately insufficient for either legacy node layout.
func InitResident(tx *bolt.Tx) (*Resident, error) {
	if tx == nil || tx.DB() == nil || !tx.Writable() {
		return nil, corrupt
	}
	for _, key := range [][]byte{records, nodes, paths, meta} {
		if tx.Bucket(key) != nil {
			return nil, corrupt
		}
	}
	if _, err := tx.CreateBucket(records); err != nil {
		return nil, err
	}
	m, err := tx.CreateBucket(meta)
	if err != nil {
		return nil, err
	}
	if err := m.Put(layoutMarker, []byte(residentLayout)); err != nil {
		return nil, err
	}
	if err := m.Put(rootKey, empty[:]); err != nil {
		return nil, err
	}
	// A rolled-back initializer must not work with a later, unrelated
	// creation at the same DB and transaction number.
	r := &Resident{db: tx.DB(), root: empty, index: make(map[digest]node), version: tx.ID(), creating: tx}
	tx.OnCommit(func() { r.creating = nil })
	return r, nil
}

func residentRoot(tx *bolt.Tx) (digest, error) {
	m := tx.Bucket(meta)
	if m == nil || !bytes.Equal(m.Get(layoutMarker), []byte(residentLayout)) ||
		tx.Bucket(records) == nil || tx.Bucket(nodes) != nil || tx.Bucket(paths) != nil {
		return digest{}, corrupt
	}
	v := m.Get(rootKey)
	if len(v) != len(digest{}) {
		return digest{}, corrupt
	}
	return digest(v), nil
}

// LoadResident reconstructs the complete index from a committed read
// transaction. Existing disk layouts have no resident handle.
func LoadResident(tx *bolt.Tx) (*Resident, error) {
	if tx == nil || tx.DB() == nil {
		return nil, corrupt
	}
	m := tx.Bucket(meta)
	if m == nil {
		return nil, corrupt
	}
	if !bytes.Equal(m.Get(layoutMarker), []byte(residentLayout)) {
		_, _, err := openIndex(tx)
		return nil, err
	}
	if tx.Writable() {
		return nil, corrupt
	}
	root, err := residentRoot(tx)
	if err != nil {
		return nil, err
	}
	r := &Resident{db: tx.DB(), root: root, version: tx.ID()}
	if _, err := audit(tx, root, nodeIndex{resident: r}, true); err != nil {
		return nil, err
	}
	return r, nil
}

// Each view must match the handle's database and committed root. A write
// transaction can have one Apply, then must commit or roll back before
// accessing the index again. No staged nodes are exposed to a reader.
func (r *Resident) openIndex(tx *bolt.Tx) (digest, nodeIndex, error) {
	if r == nil {
		return openIndex(tx)
	}
	if !r.validView(tx) {
		return digest{}, nodeIndex{}, corrupt
	}
	root, err := residentRoot(tx)
	if err != nil || !r.validRoot(root) {
		return digest{}, nodeIndex{}, corrupt
	}
	return root, nodeIndex{resident: r}, nil
}

func (r *Resident) validView(tx *bolt.Tx) bool {
	return tx != nil && r.db != nil && tx.DB() == r.db && tx.ID() >= r.version && r.index != nil &&
		(r.creating == nil || r.creating == tx) && r.applied.Value() != tx
}

func (r *Resident) validRoot(root digest) bool {
	if root != r.root || (root == empty) != (len(r.index) == 0) {
		return false
	}
	if root == empty {
		return true
	}
	_, ok := r.index[root]
	return ok
}

// ReadOnly returns a serial reader for this resident index and one read
// transaction. Discard the reader before leaving the transaction. Its
// bucket and stored root are immutable in that snapshot. Recheck the live
// binding and authenticate the record or its absence on every lookup.
func (r *Resident) ReadOnly(tx *bolt.Tx) func([]byte) ([]byte, error) {
	var root digest
	var data *bolt.Bucket
	return func(key []byte) ([]byte, error) {
		if len(key) == 0 || len(key) > bolt.MaxKeySize {
			return nil, badKey
		}
		if r == nil || tx == nil || tx.Writable() {
			return nil, corrupt
		}
		if data == nil {
			var err error
			root, _, err = r.openIndex(tx)
			if err != nil {
				return nil, err
			}
			data = tx.Bucket(records)
			if data == nil {
				return nil, corrupt
			}
		} else if !r.validView(tx) || !r.validRoot(root) {
			return nil, corrupt
		}
		return nodeIndex{resident: r}.getRecord(root, data, key)
	}
}

// A weak identity guard distinguishes a retry after rollback, which can
// have the same transaction number, without retaining its staged maps.
func (r *Resident) publish(tx *bolt.Tx, root digest, added map[digest]node, removed map[digest]struct{}) {
	r.applied = weak.Make(tx)
	version := tx.ID()
	tx.OnCommit(func() {
		for id := range removed {
			delete(r.index, id)
		}
		for id, n := range added {
			r.index[id] = n
		}
		r.root, r.version = root, version
		r.applied = weak.Pointer[bolt.Tx]{}
	})
}

// Encoding a malformed in-memory depth or unused leaf slot could otherwise
// discard information. Authenticate the same canonical bytes as a disk read.
func (r *Resident) encoded(id digest, buf *[98]byte) []byte {
	n, ok := r.index[id]
	if !ok || n.depth < 0 || n.depth > 256 || (n.depth == 256 && n.child[1] != (digest{})) {
		return nil
	}
	return n.encodeInto(buf)
}
