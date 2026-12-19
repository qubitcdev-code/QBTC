package qtree

import (
	"bytes"
	"slices"

	bolt "go.etcd.io/bbolt"
)

// Leaf depth and the unused second child are constant. Keep just the two
// authenticated digests per record during the full audit sort.
type auditLeaf struct {
	path, valueHash digest
}

// Audit reconstructs a canonical tree from raw data without calling the
// incremental algorithm. It checks every stored node and rejects orphans.
func Audit(tx *bolt.Tx) (digest, error) {
	return (*Resident)(nil).Audit(tx)
}

func (r *Resident) Audit(tx *bolt.Tx) (digest, error) {
	root, idx, err := r.openIndex(tx)
	if err != nil {
		return digest{}, err
	}
	return audit(tx, root, idx, false)
}

// Only LoadResident supplies a new, unpublished index. A normal audit
// compares each independently rebuilt node without modifying the index.
func audit(tx *bolt.Tx, root digest, idx nodeIndex, build bool) (digest, error) {
	var leaves []auditLeaf
	err := walkRecords(tx, func(k, v []byte) error {
		leaves = append(leaves, auditLeaf{hash('K', k), hash('V', v)})
		return nil
	})
	if err != nil {
		return digest{}, err
	}
	slices.SortFunc(leaves, func(a, b auditLeaf) int { return bytes.Compare(a.path[:], b.path[:]) })
	if build {
		idx.resident.index = make(map[digest]node, max(0, 2*len(leaves)-1))
	}
	expected := empty
	count := 0
	if len(leaves) != 0 {
		expected, err = rebuild(idx, leaves, 0, build)
		if err != nil {
			return digest{}, err
		}
		count = 2*len(leaves) - 1
	}
	if idx.resident != nil {
		count -= len(idx.resident.index)
	} else if idx.bucket != nil {
		err = idx.bucket.ForEach(func(k, v []byte) error {
			count--
			if count < 0 || v == nil {
				return corrupt
			}
			return nil
		})
		if err != nil {
			return digest{}, err
		}
	}
	if root != expected || count != 0 {
		return digest{}, corrupt
	}
	return root, nil
}

func rebuild(idx nodeIndex, leaves []auditLeaf, bits int, build bool) (digest, error) {
	n := node{depth: 256, path: leaves[0].path, child: [2]digest{leaves[0].valueHash}}
	if len(leaves) > 1 {
		d := common(n.path, leaves[len(leaves)-1].path)
		if d == 256 {
			return digest{}, corrupt
		}
		i := 0
		for bit(leaves[i].path, d) == 0 {
			i++
		}
		left, err := rebuild(idx, leaves[:i], d+1, build)
		if err != nil {
			return digest{}, err
		}
		right, err := rebuild(idx, leaves[i:], d+1, build)
		if err != nil {
			return digest{}, err
		}
		n = node{depth: d, path: prefix(n.path, d), child: [2]digest{left, right}}
	}
	var buf [98]byte
	raw := n.encodeInto(&buf)
	id := hash(raw[0], raw[1:])
	if build {
		idx.resident.index[id] = n
	} else if idx.resident != nil {
		if got, ok := idx.resident.index[id]; !ok || got != n {
			return digest{}, corrupt
		}
	} else if !bytes.Equal(raw, idx.lookup(id, n.path, bits)) {
		return digest{}, corrupt
	}
	return id, nil
}
