// Package qtree implements the isolated QNR2 experimental commitment.
package qtree

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math/bits"
	"slices"

	bolt "go.etcd.io/bbolt"
)

type digest = [32]byte

var (
	records = []byte("qnr2.tree.data")
	nodes   = []byte("qnr2.tree.nodes")
	meta    = []byte("qnr2.tree.meta")
	rootKey = []byte("root")
	empty   = hash('E')
	corrupt = errors.New("inconsistent QNR2 tree")
	badKey  = errors.New("invalid QNR2 record key")
)

func hash(tag byte, fields ...[]byte) (out digest) {
	h := sha256.New()
	h.Write([]byte("QNR2/tree/"))
	h.Write([]byte{tag})
	for _, f := range fields {
		h.Write(f)
	}
	h.Sum(out[:0])
	return
}

func common(a, b digest) int {
	for i, v := range a {
		if v != b[i] {
			return 8*i + bits.LeadingZeros8(v^b[i])
		}
	}
	return 256
}

func prefix(path digest, d int) digest {
	path[d/8] &= byte(0xff << (8 - d%8))
	clear(path[d/8+1:])
	return path
}

func bit(path digest, d int) byte {
	return path[d/8] >> (7 - d%8) & 1
}

type node struct {
	depth int // 256 denotes a leaf
	path  digest
	child [2]digest // leaf uses child[0] as value hash
}

func leaf(path digest, value []byte) node {
	return node{depth: 256, path: path, child: [2]digest{hash('V', value)}}
}

func (n node) encode() []byte {
	return n.encodeInto(new([98]byte))
}

func (n node) encodeInto(buf *[98]byte) []byte {
	if n.depth == 256 {
		b := buf[:65]
		b[0] = 'L'
		copy(b[1:], n.path[:])
		copy(b[33:], n.child[0][:])
		return b
	}
	b := buf[:]
	b[0] = 'B'
	b[1] = byte(n.depth)
	copy(b[2:], n.path[:])
	copy(b[34:], n.child[0][:])
	copy(b[66:], n.child[1][:])
	return b
}

func decode(b []byte, id digest) (node, error) {
	var n node
	switch {
	case len(b) == 65 && b[0] == 'L':
		n.depth = 256
		n.path = digest(b[1:])
		n.child[0] = digest(b[33:])
	case len(b) == 98 && b[0] == 'B':
		n.depth = int(b[1])
		n.path = digest(b[2:])
		n.child = [2]digest{digest(b[34:]), digest(b[66:])}
		if n.path != prefix(n.path, n.depth) || n.child[0] == empty || n.child[1] == empty || n.child[0] == n.child[1] {
			return node{}, corrupt
		}
	default:
		return node{}, corrupt
	}
	if hash(b[0], b[1:]) != id {
		return node{}, corrupt
	}
	return n, nil
}

// Root returns the stored digest without walking the tree.
func Root(tx *bolt.Tx) (digest, error) {
	return (*Resident)(nil).Root(tx)
}

func (r *Resident) Root(tx *bolt.Tx) (digest, error) {
	root, _, err := r.openIndex(tx)
	return root, err
}

// Walk visits raw records in key order. Slices are read-only and transaction
// scoped. Use Audit for authentication.
func Walk(tx *bolt.Tx, visit func([]byte, []byte) error) error {
	return (*Resident)(nil).Walk(tx, visit)
}

func (r *Resident) Walk(tx *bolt.Tx, visit func([]byte, []byte) error) error {
	if _, err := r.Root(tx); err != nil {
		return err
	}
	return walkRecords(tx, visit)
}

func walkRecords(tx *bolt.Tx, visit func([]byte, []byte) error) error {
	if data := tx.Bucket(records); data != nil {
		return data.ForEach(func(k, v []byte) error {
			if v == nil {
				return corrupt
			}
			return visit(k, v)
		})
	}
	return nil
}

// A node superseded inside this batch never reached storage. Only
// retire nodes from the snapshot. Keep the two sets separate because
// an edit can also restore a retired node by its original digest.
type batch struct {
	resident *Resident
	plan     *Prepared
	tree     *bolt.Bucket
	staged   map[digest]node
	retired  map[digest]struct{}
	byPath   bool
	pending  map[string]*locatedNode
}

func newBatch(tree *bolt.Bucket) batch {
	return batch{tree: tree, staged: make(map[digest]node), retired: make(map[digest]struct{})}
}

func (b batch) read(id digest) (node, error) {
	if n, ok := b.staged[id]; ok {
		// Private, immutable copy hashed by save.
		return n, nil
	}
	if _, gone := b.retired[id]; gone {
		return node{}, corrupt
	}
	if b.resident != nil {
		var buf [98]byte
		n, err := decode(b.resident.encoded(id, &buf), id)
		if b.plan != nil && err == nil {
			b.plan.observe(id, n)
		}
		return n, err
	}
	if b.tree == nil {
		return node{}, corrupt
	}
	return decode(b.tree.Get(id[:]), id)
}

func (b batch) save(n node) digest {
	var buf [98]byte
	raw := n.encodeInto(&buf)
	id := hash(raw[0], raw[1:])
	b.staged[id] = n
	return id
}

func (b batch) retire(id digest) {
	if _, ok := b.staged[id]; ok {
		delete(b.staged, id)
		return
	}
	b.retired[id] = struct{}{}
}

func (b batch) flush() error {
	if b.byPath {
		return b.flushPaths()
	}
	ids := make([]digest, 0, len(b.staged)+len(b.retired))
	for id := range b.retired {
		if _, restored := b.staged[id]; !restored {
			ids = append(ids, id)
		}
	}
	for id := range b.staged {
		if _, restored := b.retired[id]; !restored {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, c digest) int { return bytes.Compare(a[:], c[:]) })
	for _, id := range ids {
		if n, ok := b.staged[id]; ok {
			if err := b.tree.Put(id[:], n.encode()); err != nil {
				return err
			}
		} else if err := b.tree.Delete(id[:]); err != nil {
			return err
		}
	}
	return nil
}

type edit struct {
	path          digest
	before, after []byte
}

// update verifies the old record while descending. Without staging maps
// this is a read-only lookup.
func (b batch) update(id digest, e edit, minDepth int) (digest, error) {
	var n node
	shared := 0
	if id != empty {
		var err error
		n, err = b.readAt(id, e.path, minDepth)
		if err != nil {
			return digest{}, err
		}
		shared = common(n.path, e.path)
		if n.depth < minDepth || shared < minDepth {
			return digest{}, corrupt
		}
		if shared >= n.depth && n.depth < 256 {
			side := bit(e.path, n.depth)
			next, err := b.update(n.child[side], e, n.depth+1)
			if err != nil {
				return digest{}, err
			}
			if next == n.child[side] {
				return id, nil
			}
			b.removeAt(id, n.path, minDepth)
			if next == empty {
				return b.promote(n, 1-side, minDepth)
			}
			n.child[side] = next
			return b.insertAt(n, minDepth)
		}
	}
	if id != empty && shared == 256 {
		if e.before == nil || n != leaf(e.path, e.before) {
			return digest{}, corrupt
		}
	} else if e.before != nil {
		return digest{}, corrupt
	}
	if (b.staged == nil && b.pending == nil) || (e.before == nil && e.after == nil) {
		return id, nil
	}
	if e.before != nil {
		b.removeAt(id, n.path, minDepth)
	}
	if e.after == nil {
		return empty, nil
	}
	added := leaf(e.path, e.after)
	if id == empty || e.before != nil {
		return b.insertAt(added, minDepth)
	}
	// Splitting an edge moves the original subtree to a longer prefix.
	// A digest-indexed subtree already lives at its final key.
	if b.byPath {
		b.removeAt(id, n.path, minDepth)
		if _, err := b.insertAt(n, shared+1); err != nil {
			return digest{}, err
		}
	}
	child, err := b.insertAt(added, shared+1)
	if err != nil {
		return digest{}, err
	}
	parent := node{depth: shared, path: prefix(e.path, shared)}
	side := bit(e.path, shared)
	parent.child[side], parent.child[1-side] = child, id
	return b.insertAt(parent, minDepth)
}

// Get returns an authenticated copy, or nil for absence.
func Get(tx *bolt.Tx, key []byte) ([]byte, error) {
	return (*Resident)(nil).Get(tx, key)
}

func (r *Resident) Get(tx *bolt.Tx, key []byte) ([]byte, error) {
	if len(key) == 0 || len(key) > bolt.MaxKeySize {
		return nil, badKey
	}
	root, idx, err := r.openIndex(tx)
	if err != nil {
		return nil, err
	}
	data := tx.Bucket(records)
	if data == nil {
		return nil, nil
	}
	return idx.getRecord(root, data, key)
}

func (idx nodeIndex) getRecord(root digest, data *bolt.Bucket, key []byte) ([]byte, error) {
	v := data.Get(key)
	if v == nil && data.Bucket(key) != nil {
		return nil, corrupt
	}
	_, err := batch{tree: idx.bucket, byPath: idx.byPath, resident: idx.resident}.update(root, edit{path: hash('K', key), before: v}, 0)
	if err != nil {
		return nil, err
	}
	return bytes.Clone(v), nil
}

// Preview returns the same digest as Apply without modifying the
// transaction. Each raw key has just one final edit, so its previous
// value comes from the snapshot. Intermediate paths live in the private batch.
func Preview(tx *bolt.Tx, changes map[string][]byte) (digest, error) {
	return updateRoot(tx, changes, false)
}

// Apply writes one final value per key. Nil removes a record. The caller
// must roll back the entire transaction on error.
func Apply(tx *bolt.Tx, changes map[string][]byte) (digest, error) {
	return updateRoot(tx, changes, true)
}

func updateRoot(tx *bolt.Tx, changes map[string][]byte, write bool) (digest, error) {
	return (*Resident)(nil).updateRoot(tx, changes, write, nil)
}

func (r *Resident) Preview(tx *bolt.Tx, changes map[string][]byte) (digest, error) {
	return r.updateRoot(tx, changes, false, nil)
}

func (r *Resident) Apply(tx *bolt.Tx, changes map[string][]byte) (digest, error) {
	return r.updateRoot(tx, changes, true, nil)
}

func (r *Resident) updateRoot(tx *bolt.Tx, changes map[string][]byte, write bool, plan *Prepared) (digest, error) {
	root, idx, err := r.openIndex(tx)
	if err != nil {
		return digest{}, err
	}
	keys := make([]string, 0, len(changes))
	for k := range changes {
		if len(k) == 0 || len(k) > bolt.MaxKeySize {
			return digest{}, badKey
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if write && r == nil && idx.bucket == nil {
		for _, name := range [][]byte{records, nodes, meta} {
			if _, err := tx.CreateBucket(name); err != nil {
				return digest{}, err
			}
		}
		idx.bucket = tx.Bucket(nodes)
	}
	data := tx.Bucket(records)
	var b batch
	if idx.byPath {
		b = batch{tree: idx.bucket, byPath: true, pending: make(map[string]*locatedNode)}
	} else {
		b = newBatch(idx.bucket)
		b.resident = r
		b.plan = plan
	}
	for _, key := range keys {
		k, v := []byte(key), changes[key]
		var old []byte
		if data != nil {
			old = data.Get(k)
			if old == nil && data.Bucket(k) != nil {
				return digest{}, corrupt
			}
		}
		root, err = b.update(root, edit{path: hash('K', k), before: old, after: v}, 0)
		if err != nil {
			return digest{}, err
		}
		if !write {
			if plan != nil {
				plan.record(k, old, v)
			}
			continue
		}
		if err := writeRecord(data, k, bytes.Clone(v)); err != nil {
			return digest{}, err
		}
	}
	if !write {
		if plan != nil {
			plan.root, plan.staged, plan.retired = root, b.staged, b.retired
		}
		return root, nil
	}
	if r == nil {
		if err := b.flush(); err != nil {
			return digest{}, err
		}
	}
	return r.finish(tx, root, b.staged, b.retired)
}

// The value must remain immutable until the transaction finishes.
func writeRecord(data *bolt.Bucket, k, v []byte) error {
	if v == nil {
		return data.Delete(k)
	}
	return data.Put(k, v)
}

func (r *Resident) finish(tx *bolt.Tx, root digest, staged map[digest]node, retired map[digest]struct{}) (digest, error) {
	if err := tx.Bucket(meta).Put(rootKey, root[:]); err != nil {
		return digest{}, err
	}
	if r != nil {
		r.publish(tx, root, staged, retired)
	}
	return root, nil
}
