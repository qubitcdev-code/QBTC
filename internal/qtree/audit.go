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

// A scan visits strictly increasing keys and may reuse the buffers as
// soon as each visit returns. It must stop and return the first error.
type snapshotScan = func(visit func(key, value []byte) error) error

const legacySnapshotRecords = 1 << 20

type snapshotLimits struct {
	records, rawBytes int
}

func pagedLimits() snapshotLimits {
	return snapshotLimits{records: 2_359_296, rawBytes: 100 << 20}
}

// SnapshotRoot computes a commitment from strictly ordered raw records. It
// accepts at most 64 MiB of leaf digests, enough for every 32 MiB portable
// checkpoint. It cannot validate an existing database. Use Audit for that.
func SnapshotRoot(count int, scan snapshotScan) (digest, error) {
	return snapshotLimits{records: legacySnapshotRecords}.root(count, scan)
}

// PagedSnapshotRoot applies the paged format's limits to the reconstructed
// records, including the key prefixes and values omitted from ID pages.
func PagedSnapshotRoot(count int, scan snapshotScan) (digest, error) {
	return pagedLimits().root(count, scan)
}

func (l snapshotLimits) root(count int, scan snapshotScan) (digest, error) {
	leaves, err := l.leaves(count, scan, nil)
	if err != nil {
		return digest{}, err
	}
	return reconstruct(leaves, nil)
}

func (l snapshotLimits) leaves(count int, scan snapshotScan, put func([]byte, []byte) error) ([]auditLeaf, error) {
	if count < 0 || count > l.records || scan == nil {
		return nil, corrupt
	}
	// Only the original read-only entry point bounds the digest count alone.
	remaining := l.rawBytes
	leaves := make([]auditLeaf, 0, count)
	var prev []byte
	var failed error
	err := scan(func(k, v []byte) error {
		if failed != nil {
			return failed
		}
		if len(leaves) == count || len(k) > bolt.MaxKeySize ||
			bytes.Compare(prev, k) >= 0 || v == nil {
			failed = corrupt
			return failed
		}
		if l.rawBytes != 0 {
			if len(k) > remaining || len(v) > remaining-len(k) {
				failed = corrupt
				return failed
			}
			remaining -= len(k) + len(v)
		}
		if put != nil {
			if failed = put(k, v); failed != nil {
				return failed
			}
		}
		prev = append(prev[:0], k...)
		leaves = append(leaves, auditLeaf{hash('K', k), hash('V', v)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if failed != nil {
		return nil, failed
	}
	if len(leaves) != count {
		return nil, corrupt
	}
	return leaves, nil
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
	if !build && idx.resident != nil {
		// A full binary tree with L leaves has 2L-1 nodes. Use this
		// only as a capacity hint. Rebuild from every raw record even
		// if the resident map has missing or extra nodes.
		n := len(idx.resident.index)
		leaves = make([]auditLeaf, 0, n/2+n%2)
	}
	err := walkRecords(tx, func(k, v []byte) error {
		leaves = append(leaves, auditLeaf{hash('K', k), hash('V', v)})
		return nil
	})
	if err != nil {
		return digest{}, err
	}
	if build {
		idx.resident.index = make(map[digest]node, max(0, 2*len(leaves)-1))
	}
	expected, err := reconstruct(leaves, func(n node, bits int, id digest) error {
		if build {
			idx.resident.index[id] = n
		} else if idx.resident != nil {
			if got, ok := idx.resident.index[id]; !ok || got != n {
				return corrupt
			}
		} else {
			var buf [98]byte
			if !bytes.Equal(n.encodeInto(&buf), idx.lookup(id, n.path, bits)) {
				return corrupt
			}
		}
		return nil
	})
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

// A visitor sees each completed node once, after both children. The
// incoming edge length is zero at the root and parent depth + 1 below it.
type nodeVisitor func(n node, bits int, id digest) error

func reconstruct(leaves []auditLeaf, visit nodeVisitor) (digest, error) {
	if len(leaves) == 0 {
		return empty, nil
	}
	slices.SortFunc(leaves, func(a, b auditLeaf) int { return bytes.Compare(a.path[:], b.path[:]) })
	return rebuild(leaves, 0, visit)
}

func rebuild(leaves []auditLeaf, bits int, visit nodeVisitor) (digest, error) {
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
		left, err := rebuild(leaves[:i], d+1, visit)
		if err != nil {
			return digest{}, err
		}
		right, err := rebuild(leaves[i:], d+1, visit)
		if err != nil {
			return digest{}, err
		}
		n = node{depth: d, path: prefix(n.path, d), child: [2]digest{left, right}}
	}
	var buf [98]byte
	raw := n.encodeInto(&buf)
	id := hash(raw[0], raw[1:])
	if visit != nil {
		if err := visit(n, bits, id); err != nil {
			return digest{}, err
		}
	}
	return id, nil
}
