package qtree

import (
	"bytes"
	"slices"

	bolt "go.etcd.io/bbolt"
)

var (
	paths        = []byte("qnr2.tree.paths")
	layoutMarker = []byte("layout")
	pathLayout   = []byte("paths/1")
)

// InitPaths selects the path index only for an empty tree. In particular,
// opening an existing tree never creates a missing component.
func InitPaths(tx *bolt.Tx) error {
	for _, name := range [][]byte{records, nodes, paths, meta} {
		if tx.Bucket(name) != nil {
			return corrupt
		}
	}
	for _, name := range [][]byte{records, paths, meta} {
		if _, err := tx.CreateBucket(name); err != nil {
			return err
		}
	}
	m := tx.Bucket(meta)
	if err := m.Put(layoutMarker, pathLayout); err != nil {
		return err
	}
	return m.Put(rootKey, empty[:])
}

type nodeIndex struct {
	resident *Resident
	bucket   *bolt.Bucket
	byPath   bool
}

func openIndex(tx *bolt.Tx) (digest, nodeIndex, error) {
	if tx == nil || tx.DB() == nil {
		return digest{}, nodeIndex{}, corrupt
	}
	m, data := tx.Bucket(meta), tx.Bucket(records)
	old, current := tx.Bucket(nodes), tx.Bucket(paths)
	if m == nil && data == nil && old == nil && current == nil {
		return empty, nodeIndex{}, nil
	}
	if m == nil || data == nil || len(m.Get(rootKey)) != 32 {
		return digest{}, nodeIndex{}, corrupt
	}
	root := digest(m.Get(rootKey))
	key, marker := m.Cursor().Seek(layoutMarker)
	marked := bytes.Equal(key, layoutMarker)
	switch {
	case old != nil && current == nil && !marked:
		return root, nodeIndex{bucket: old}, nil
	case old == nil && current != nil && marked && bytes.Equal(marker, pathLayout):
		return root, nodeIndex{bucket: current, byPath: true}, nil
	default:
		return digest{}, nodeIndex{}, corrupt
	}
}

// incoming keeps the parent's prefix and the selected edge. A stop bit
// distinguishes ancestors even for paths ending in a run of zeros.
func incoming(path digest, bits int) string {
	var key [33]byte
	i := bits / 8
	copy(key[:i], path[:i])
	if i < len(path) {
		key[i] = path[i] & byte(0xff<<(8-bits%8))
	}
	key[i] |= 0x80 >> (bits % 8)
	return string(key[:i+1])
}

func (idx nodeIndex) lookup(id, path digest, bits int) []byte {
	if idx.resident != nil {
		return idx.resident.encoded(id, new([98]byte))
	}
	if idx.byPath {
		return idx.bucket.Get([]byte(incoming(path, bits)))
	}
	return idx.bucket.Get(id[:])
}

// A nil entry vacates the location. All other entries own immutable
// node bytes and the digest computed when they were staged.
type locatedNode struct {
	id digest
	n  node
}

func (b batch) readAt(id, path digest, bits int) (node, error) {
	if !b.byPath {
		return b.read(id)
	}
	key := incoming(path, bits)
	if entry, ok := b.pending[key]; ok {
		if entry == nil || entry.id != id {
			return node{}, corrupt
		}
		return entry.n, nil
	}
	return decode(b.tree.Get([]byte(key)), id)
}

func (b batch) removeAt(id, path digest, bits int) {
	if b.byPath {
		b.pending[incoming(path, bits)] = nil
	} else {
		b.retire(id)
	}
}

// A replacement must remove the authenticated old node first. Never
// overwrite an unexpected occupant, including a nested bucket.
func (b batch) insertAt(n node, bits int) (digest, error) {
	if !b.byPath {
		return b.save(n), nil
	}
	key := incoming(n.path, bits)
	if v, dirty := b.pending[key]; dirty {
		if v != nil {
			return digest{}, corrupt
		}
	} else {
		// Seek also finds a nested bucket or a staged nil value.
		if found, _ := b.tree.Cursor().Seek([]byte(key)); bytes.Equal(found, []byte(key)) {
			return digest{}, corrupt
		}
	}
	var buf [98]byte
	raw := n.encodeInto(&buf)
	id := hash(raw[0], raw[1:])
	b.pending[key] = &locatedNode{id: id, n: n}
	return id, nil
}

// Promote a surviving subtree without changing its digest. Only its
// root moves. Each descendant still has the same parent branch depth.
func (b batch) promote(n node, side byte, bits int) (digest, error) {
	id := n.child[side]
	path := n.path
	path[n.depth/8] |= side << (7 - n.depth%8)
	child, err := b.readAt(id, path, n.depth+1)
	if err != nil || child.depth <= n.depth || common(child.path, path) <= n.depth {
		return digest{}, corrupt
	}
	if !b.byPath {
		return id, nil
	}
	b.removeAt(id, path, n.depth+1)
	return b.insertAt(child, bits)
}

func (b batch) flushPaths() error {
	keys := make([]string, 0, len(b.pending))
	for key := range b.pending {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		if entry := b.pending[key]; entry != nil {
			if err := b.tree.Put([]byte(key), entry.n.encode()); err != nil {
				return err
			}
		} else if err := b.tree.Delete([]byte(key)); err != nil {
			return err
		}
	}
	return nil
}
