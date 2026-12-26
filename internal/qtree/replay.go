package qtree

import (
	"bytes"
	"strings"

	bolt "go.etcd.io/bbolt"
)

// Replay reconstructs one full history in order, with no persisted input
// other than the caller's verified edits. It cannot open an existing tree,
// produce a proof or become a live index. Use a single owner, never copy
// after the first edit, and discard the reconstruction on the first error.
type Replay struct {
	root     *replayNode
	expected digest
	epoch    uint64
}

type replayNode struct {
	path, id digest
	child    [2]*replayNode
	key      string
	value    []byte
	depth    int
	checked  uint64
	dirty    bool
}

func NewReplay() *Replay { return &Replay{expected: empty, epoch: 1} }

func (r *Replay) valid() bool {
	if r == nil || r.epoch == 0 {
		return false
	}
	if r.root == nil {
		return r.expected == empty
	}
	return r.root.id == r.expected
}

// Use the same canonical preimages as the durable layouts.
func (n *replayNode) digest() digest {
	var p node
	if n.depth == 256 {
		p = leaf(n.path, n.value)
	} else {
		p = node{depth: n.depth, path: n.path, child: [2]digest{n.child[0].id, n.child[1].id}}
	}
	var buf [98]byte
	raw := p.encodeInto(&buf)
	return hash(raw[0], raw[1:])
}

// Nodes are private to a single reader. Authenticate a touched preimage
// once per block, even when many lookups and edits share the same prefix.
// A node edited or created in this block is already private and checked.
func (n *replayNode) check(epoch uint64) error {
	if n.checked == epoch {
		return nil
	}
	if n.dirty || n.depth < 0 || n.depth > 256 {
		return corrupt
	}
	if n.depth == 256 {
		if n.key == "" || n.value == nil || n.child != [2]*replayNode{} || hash('K', []byte(n.key)) != n.path {
			return corrupt
		}
	} else {
		if n.key != "" || n.value != nil || n.path != prefix(n.path, n.depth) {
			return corrupt
		}
		for side, child := range n.child {
			if child == nil || child.depth <= n.depth || child.depth > 256 || child.id == empty ||
				common(child.path, n.path) < n.depth || bit(child.path, n.depth) != byte(side) {
				return corrupt
			}
		}
		if n.child[0].id == n.child[1].id {
			return corrupt
		}
	}
	if n.digest() != n.id {
		return corrupt
	}
	n.checked = epoch
	return nil
}

// Get authenticates the path to a record or its absence. An empty value
// is present. No caller can mutate the scratch tree through this copy.
func (r *Replay) Get(key []byte) ([]byte, error) {
	if !r.valid() {
		return nil, corrupt
	}
	if len(key) == 0 || len(key) > bolt.MaxKeySize {
		r.epoch = 0
		return nil, badKey
	}
	path := hash('K', key)
	for n := r.root; n != nil; n = n.child[bit(path, n.depth)] {
		if err := n.check(r.epoch); err != nil {
			r.epoch = 0
			return nil, err
		}
		if common(path, n.path) < n.depth {
			break
		}
		if n.depth == 256 {
			if n.key != string(key) {
				r.epoch = 0
				return nil, corrupt
			}
			return bytes.Clone(n.value), nil
		}
	}
	return nil, nil
}

// Apply consumes one final edit per key. It mutates only this disposable
// reconstruction. A partial edit poisons the tree instead of publishing
// intermediate nodes. The caller must check every returned journal root.
func (r *Replay) Apply(changes map[string][]byte) (digest, error) {
	if !r.valid() || r.epoch == ^uint64(0) {
		return digest{}, corrupt
	}
	epoch := r.epoch
	r.epoch = 0
	seen := make(map[digest]struct{}, len(changes))
	for key, value := range changes {
		if key == "" || len(key) > bolt.MaxKeySize {
			return digest{}, badKey
		}
		path := hash('K', []byte(key))
		// A deletion must not mask a different key with the same path.
		if _, ok := seen[path]; ok {
			return digest{}, corrupt
		}
		seen[path] = struct{}{}
		next, err := r.root.edit(epoch, path, key, value)
		if err != nil {
			return digest{}, err
		}
		r.root = next
	}
	r.expected = r.root.refresh()
	r.epoch = epoch + 1
	return r.expected, nil
}

func replayLeaf(epoch uint64, path digest, key string, value []byte) *replayNode {
	return &replayNode{
		depth: 256, path: path, key: strings.Clone(key), value: bytes.Clone(value),
		checked: epoch, dirty: true,
	}
}

func (n *replayNode) edit(epoch uint64, path digest, key string, value []byte) (*replayNode, error) {
	if n == nil {
		if value == nil {
			return nil, nil
		}
		return replayLeaf(epoch, path, key, value), nil
	}
	if err := n.check(epoch); err != nil {
		return nil, err
	}
	if shared := common(n.path, path); shared < n.depth {
		if value == nil {
			return n, nil
		}
		parent := &replayNode{depth: shared, path: prefix(path, shared), checked: epoch, dirty: true}
		side := bit(path, shared)
		parent.child[1-side] = n
		parent.child[side] = replayLeaf(epoch, path, key, value)
		return parent, nil
	}
	if n.depth == 256 {
		if n.key != key {
			return nil, corrupt
		}
		if value == nil {
			return nil, nil
		}
		n.value = bytes.Clone(value)
	} else {
		side := bit(path, n.depth)
		child, err := n.child[side].edit(epoch, path, key, value)
		if err != nil {
			return nil, err
		}
		if child == nil {
			sibling := n.child[1-side]
			return sibling, sibling.check(epoch)
		}
		n.child[side] = child
	}
	n.dirty = true
	return n, nil
}

// Rehash each changed ancestor exactly once after all edits.
func (n *replayNode) refresh() digest {
	if n == nil {
		return empty
	}
	if n.dirty {
		if n.depth < 256 {
			n.child[0].refresh()
			n.child[1].refresh()
		}
		n.id = n.digest()
		n.dirty = false
	}
	return n.id
}
