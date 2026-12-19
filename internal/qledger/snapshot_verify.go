package qledger

import (
	"bytes"
	"maps"
	"slices"
	"sort"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
)

// Only a checkpoint at height one directly references row zero. Recompute
// the parent chain from the pinned manifest, independent of the file.
func genesisChain(g State) (utxo.Hash, error) {
	root, err := qtree.SnapshotRoot(len(g.changes), func(visit func([]byte, []byte) error) error {
		for _, k := range slices.Sorted(maps.Keys(g.changes)) {
			if err := visit([]byte(k), g.changes[k]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return utxo.Hash{}, err
	}
	_, chain := record(utxo.Hash{}, root, 0, g.network[:])
	return chain, nil
}

// verifyTree authenticates a read-only snapshot. Follower, restore and
// journal verification still require a fully audited mutable database.
func (s *snapshotData) verifyTree(g State) error {
	if s.base.state.height == 1 {
		chain, err := genesisChain(g)
		if err != nil || chain != s.parent {
			return errSnapshot
		}
	}
	if len(s.leaves) < 4 || len(s.leaves) > maxSnapshotSize {
		return errSnapshot
	}
	n := le.Uint32(s.leaves)
	if n == 0 || n > uint32((len(s.leaves)-4)/minRecordSize) {
		return errSnapshot
	}
	ids := 0
	root, err := qtree.SnapshotRoot(int(n), func(visit func([]byte, []byte) error) error {
		return walkSnapshot(s.leaves, func(k, v []byte) error {
			if k[0] == 'I' {
				ids++
			}
			return visit(k, v)
		})
	})
	if err != nil || root != s.base.root {
		return errSnapshot
	}

	// The verified raw order is C, H, I. All IDs form a contiguous suffix
	// of 33-byte keys and one-byte values. Search those original bytes
	// without retaining a second copy of every permanent ID.
	const width = 33 + 1
	table := s.leaves[len(s.leaves)-ids*width:]
	getID := func(key []byte) ([]byte, error) {
		i, ok := sort.Find(ids, func(i int) int {
			return bytes.Compare(key, table[i*width:i*width+33])
		})
		if !ok {
			return nil, errSnapshot
		}
		return table[i*width+33 : (i+1)*width], nil
	}
	for k, want := range g.changes {
		if k[0] == 'I' {
			if v, err := getID([]byte(k)); err != nil || !bytes.Equal(v, want) {
				return errSnapshot
			}
		}
	}
	return s.base.state.auditRecords(func(visit func([]byte, []byte) error) error {
		return walkSnapshot(s.leaves, visit)
	}, getID)
}
