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

type reconstruction uint8

const (
	checkIndex reconstruction = iota
	buildIndex
	recordsOnly
)

// SnapshotRoot computes a commitment from strictly ordered raw records. It
// accepts at most 64 MiB of leaf digests, enough for every 32 MiB portable
// checkpoint. It cannot validate an existing database. Use Audit for that.
func SnapshotRoot(count int, scan func(func([]byte, []byte) error) error) (digest, error) {
	if count < 0 || count > 1<<20 || scan == nil {
		return digest{}, corrupt
	}
	leaves := make([]auditLeaf, 0, count)
	var prev []byte
	var invalid bool
	err := scan(func(k, v []byte) error {
		if invalid || len(leaves) == count || len(k) > bolt.MaxKeySize ||
			bytes.Compare(prev, k) >= 0 || v == nil {
			invalid = true
			return corrupt
		}
		prev = append(prev[:0], k...)
		leaves = append(leaves, auditLeaf{hash('K', k), hash('V', v)})
		return nil
	})
	if err != nil {
		return digest{}, err
	}
	if invalid || len(leaves) != count {
		return digest{}, corrupt
	}
	return reconstruct(nodeIndex{}, leaves, recordsOnly)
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
	mode := checkIndex
	if build {
		mode = buildIndex
		idx.resident.index = make(map[digest]node, max(0, 2*len(leaves)-1))
	}
	expected, err := reconstruct(idx, leaves, mode)
	if err != nil {
		return digest{}, err
	}
	count := max(0, 2*len(leaves)-1)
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

func reconstruct(idx nodeIndex, leaves []auditLeaf, mode reconstruction) (digest, error) {
	if len(leaves) == 0 {
		return empty, nil
	}
	slices.SortFunc(leaves, func(a, b auditLeaf) int { return bytes.Compare(a.path[:], b.path[:]) })
	return rebuild(idx, leaves, 0, mode)
}

func rebuild(idx nodeIndex, leaves []auditLeaf, bits int, mode reconstruction) (digest, error) {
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
		left, err := rebuild(idx, leaves[:i], d+1, mode)
		if err != nil {
			return digest{}, err
		}
		right, err := rebuild(idx, leaves[i:], d+1, mode)
		if err != nil {
			return digest{}, err
		}
		n = node{depth: d, path: prefix(n.path, d), child: [2]digest{left, right}}
	}
	var buf [98]byte
	raw := n.encodeInto(&buf)
	id := hash(raw[0], raw[1:])
	switch mode {
	case recordsOnly:
		// No local index exists for a read-only portable file.
	case buildIndex:
		idx.resident.index[id] = n
	case checkIndex:
		if idx.resident != nil {
			if got, ok := idx.resident.index[id]; !ok || got != n {
				return digest{}, corrupt
			}
		} else if !bytes.Equal(raw, idx.lookup(id, n.path, bits)) {
			return digest{}, corrupt
		}
	default:
		return digest{}, corrupt
	}
	return id, nil
}
