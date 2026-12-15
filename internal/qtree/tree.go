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
	if n.depth == 256 {
		b := make([]byte, 65)
		b[0] = 'L'
		copy(b[1:], n.path[:])
		copy(b[33:], n.child[0][:])
		return b
	}
	b := make([]byte, 98)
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
	m := tx.Bucket(meta)
	data, tree := tx.Bucket(records), tx.Bucket(nodes)
	if m == nil && data == nil && tree == nil {
		return empty, nil
	}
	if m == nil || data == nil || tree == nil {
		return digest{}, corrupt
	}
	b := m.Get(rootKey)
	if len(b) != 32 {
		return digest{}, corrupt
	}
	return digest(b), nil
}

// Walk visits raw records in key order. Slices are read-only and transaction
// scoped. Use Audit for authentication.
func Walk(tx *bolt.Tx, visit func([]byte, []byte) error) error {
	if _, err := Root(tx); err != nil {
		return err
	}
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

// Stage changed paths so large initial loads write sorted node IDs to bbolt.
type batch struct {
	tree  *bolt.Bucket
	edits map[digest][]byte
}

func (b batch) read(id digest) (node, error) {
	raw, ok := b.edits[id]
	if !ok {
		raw = b.tree.Get(id[:])
	}
	return decode(raw, id)
}

func (b batch) save(n node) digest {
	raw := n.encode()
	id := hash(raw[0], raw[1:])
	b.edits[id] = raw
	return id
}

func (b batch) flush() error {
	ids := make([]digest, 0, len(b.edits))
	for id := range b.edits {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, c digest) int { return bytes.Compare(a[:], c[:]) })
	for _, id := range ids {
		if raw := b.edits[id]; raw != nil {
			if err := b.tree.Put(id[:], raw); err != nil {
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

// update verifies the old record while descending. A nil edits map makes
// this a read-only lookup, with no pending nodes.
func (b batch) update(id digest, e edit, minDepth int) (digest, error) {
	var n node
	shared := 0
	if id != empty {
		var err error
		n, err = b.read(id)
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
			b.edits[id] = nil
			if next == empty {
				return n.child[1-side], nil
			}
			n.child[side] = next
			return b.save(n), nil
		}
	}
	if id != empty && shared == 256 {
		if e.before == nil || n != leaf(e.path, e.before) {
			return digest{}, corrupt
		}
	} else if e.before != nil {
		return digest{}, corrupt
	}
	if b.edits == nil || (e.before == nil && e.after == nil) {
		return id, nil
	}
	if e.before != nil {
		b.edits[id] = nil
	}
	if e.after == nil {
		return empty, nil
	}
	added := b.save(leaf(e.path, e.after))
	if id == empty || e.before != nil {
		return added, nil
	}
	parent := node{depth: shared, path: prefix(e.path, shared)}
	side := bit(e.path, shared)
	parent.child[side], parent.child[1-side] = added, id
	return b.save(parent), nil
}

// Get returns an authenticated copy, or nil for absence.
func Get(tx *bolt.Tx, key []byte) ([]byte, error) {
	if len(key) == 0 || len(key) > bolt.MaxKeySize {
		return nil, badKey
	}
	root, err := Root(tx)
	if err != nil {
		return nil, err
	}
	if tx.Bucket(records) == nil {
		return nil, nil
	}
	v := tx.Bucket(records).Get(key)
	_, err = batch{tree: tx.Bucket(nodes)}.update(root, edit{path: hash('K', key), before: v}, 0)
	if err != nil {
		return nil, err
	}
	return bytes.Clone(v), nil
}

// Apply writes one final value per key. Nil removes a record. The caller
// must roll back the entire transaction on error.
func Apply(tx *bolt.Tx, changes map[string][]byte) (digest, error) {
	root, err := Root(tx)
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
	for _, name := range [][]byte{records, nodes, meta} {
		if _, err := tx.CreateBucketIfNotExists(name); err != nil {
			return digest{}, err
		}
	}
	data := tx.Bucket(records)
	b := batch{tree: tx.Bucket(nodes), edits: make(map[digest][]byte)}
	for _, key := range keys {
		k, v := []byte(key), changes[key]
		old := data.Get(k)
		root, err = b.update(root, edit{path: hash('K', k), before: old, after: v}, 0)
		if err != nil {
			return digest{}, err
		}
		if v == nil {
			err = data.Delete(k)
		} else {
			err = data.Put(k, bytes.Clone(v))
		}
		if err != nil {
			return digest{}, err
		}
	}
	if err := b.flush(); err != nil {
		return digest{}, err
	}
	if err := tx.Bucket(meta).Put(rootKey, root[:]); err != nil {
		return digest{}, err
	}
	return root, nil
}
