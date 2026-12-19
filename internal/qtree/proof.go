package qtree

import (
	"bytes"

	bolt "go.etcd.io/bbolt"
)

const (
	branchSize    = 98
	leafSize      = 65
	maxProofBytes = 256*branchSize + leafSize
)

// checkPath checks each edge against the requested path. A compressed branch
// can prove absence before reaching a leaf, but it must still be a valid
// child of the preceding branch.
func checkPath(root digest, key, value []byte, read func(digest, digest, int) []byte) error {
	if len(key) == 0 || len(key) > bolt.MaxKeySize {
		return badKey
	}
	if root == empty {
		if value != nil {
			return corrupt
		}
		return nil
	}
	path := hash('K', key)
	id := root
	for minDepth := 0; ; {
		n, err := decode(read(id, path, minDepth), id)
		if err != nil {
			return err
		}
		shared := common(path, n.path)
		if n.depth < minDepth || shared < minDepth {
			return corrupt
		}
		if shared < n.depth {
			if value != nil {
				return corrupt
			}
			return nil
		}
		if n.depth == 256 {
			if value == nil || n != leaf(path, value) {
				return corrupt
			}
			return nil
		}
		id = n.child[bit(path, n.depth)]
		minDepth = n.depth + 1
	}
}

// Prove returns a detached value and the canonical path from the current
// snapshot. A nil value denotes absence. An empty slice is a present value.
func Prove(tx *bolt.Tx, key []byte) (value, proof []byte, err error) {
	return (*Resident)(nil).Prove(tx, key)
}

func (r *Resident) Prove(tx *bolt.Tx, key []byte) (value, proof []byte, err error) {
	root, idx, err := r.openIndex(tx)
	if err != nil {
		return nil, nil, err
	}
	if len(key) == 0 || len(key) > bolt.MaxKeySize {
		return nil, nil, badKey
	}
	if bucket := tx.Bucket(records); bucket != nil {
		value = bucket.Get(key)
		if value == nil && bucket.Bucket(key) != nil {
			return nil, nil, corrupt
		}
	}
	err = checkPath(root, key, value, func(id, path digest, bits int) []byte {
		b := idx.lookup(id, path, bits)
		if len(b) > branchSize {
			return nil
		}
		proof = append(proof, b...)
		return b
	})
	if err != nil {
		return nil, nil, err
	}
	return bytes.Clone(value), proof, nil
}

// Verify authenticates the exact value (or nil for absence) under root.
func Verify(root digest, key, value, proof []byte) error {
	if len(proof) > maxProofBytes {
		return corrupt
	}
	err := checkPath(root, key, value, func(digest, digest, int) []byte {
		if len(proof) == 0 {
			return nil
		}
		size := branchSize
		if proof[0] == 'L' {
			size = leafSize
		}
		if len(proof) < size {
			return nil
		}
		node := proof[:size]
		proof = proof[size:]
		return node
	})
	if err != nil {
		return err
	}
	if len(proof) != 0 {
		return corrupt
	}
	return nil
}
