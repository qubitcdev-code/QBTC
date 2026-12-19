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
	n, err := s.recordCount()
	if err != nil {
		return err
	}
	ids := 0
	compute := qtree.SnapshotRoot
	if len(s.pages) > 0 {
		compute = qtree.PagedSnapshotRoot
	}
	root, err := compute(n, func(visit func([]byte, []byte) error) error {
		return s.walk(func(k, v []byte) error {
			if k[0] == 'I' {
				ids++
			}
			return visit(k, v)
		})
	})
	if err != nil || root != s.base.root {
		return errSnapshot
	}

	// Search the original authenticated bytes without a duplicate ID map.
	// Both formats order IDs identically. V3 omits the type and value.
	const width = 33 + 1
	idAt := func(i int) []byte {
		if len(s.pages) > 0 {
			start := i % idsPerPage * 32
			return s.pages[i/idsPerPage][start : start+32]
		}
		start := len(s.leaves) - (ids-i)*width + 1
		return s.leaves[start : start+32]
	}
	getID := func(key []byte) ([]byte, error) {
		_, ok := sort.Find(ids, func(i int) int {
			return bytes.Compare(key[1:], idAt(i))
		})
		if !ok {
			return nil, errSnapshot
		}
		return []byte{1}, nil
	}
	for k, want := range g.changes {
		if k[0] == 'I' {
			if v, err := getID([]byte(k)); err != nil || !bytes.Equal(v, want) {
				return errSnapshot
			}
		}
	}
	return s.base.state.auditRecords(s.walk, getID)
}
