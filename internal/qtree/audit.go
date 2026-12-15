package qtree

import (
	"bytes"
	"slices"

	bolt "go.etcd.io/bbolt"
)

// Audit reconstructs a canonical tree from raw data without calling the
// incremental algorithm. It checks every stored node and rejects orphans.
func Audit(tx *bolt.Tx) (digest, error) {
	var leaves []node
	err := Walk(tx, func(k, v []byte) error {
		leaves = append(leaves, leaf(hash('K', k), v))
		return nil
	})
	if err != nil {
		return digest{}, err
	}
	slices.SortFunc(leaves, func(a, b node) int { return bytes.Compare(a.path[:], b.path[:]) })
	tree := tx.Bucket(nodes)
	expected := empty
	count := 0
	if len(leaves) != 0 {
		expected, err = rebuild(tree, leaves)
		if err != nil {
			return digest{}, err
		}
		count = 2*len(leaves) - 1
	}
	if tree != nil {
		err = tree.ForEach(func(k, v []byte) error {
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
	root, err := Root(tx)
	if err != nil || root != expected || count != 0 {
		return digest{}, corrupt
	}
	return root, nil
}

func rebuild(tree *bolt.Bucket, leaves []node) (digest, error) {
	n := leaves[0]
	if len(leaves) > 1 {
		d := common(n.path, leaves[len(leaves)-1].path)
		if d == 256 {
			return digest{}, corrupt
		}
		i := 0
		for bit(leaves[i].path, d) == 0 {
			i++
		}
		left, err := rebuild(tree, leaves[:i])
		if err != nil {
			return digest{}, err
		}
		right, err := rebuild(tree, leaves[i:])
		if err != nil {
			return digest{}, err
		}
		n = node{depth: d, path: prefix(n.path, d), child: [2]digest{left, right}}
	}
	raw := n.encode()
	id := hash(raw[0], raw[1:])
	if !bytes.Equal(raw, tree.Get(id[:])) {
		return digest{}, corrupt
	}
	return id, nil
}
