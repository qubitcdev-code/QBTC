package qtree

import (
	"bytes"

	bolt "go.etcd.io/bbolt"
)

// Local retention limits only. Larger edits still run the ordinary preview
// and apply paths. The numbers of added and retired nodes are bounded by
// the number of paths read and at most two new nodes per edit.
const (
	maxPreparedEdits = 512
	maxPreparedBytes = 1 << 20
	maxPreparedReads = 8192
)

type preparedEdit struct {
	key, before, after []byte
}

type observedNode struct {
	id digest
	n  node
}

// Prepared holds private changes for one resident tree. It owns its bytes
// and never holds a transaction, cursor or bucket. Only the committed
// index is shared with other readers.
type Prepared struct {
	owner             *Resident
	version, snapshot int
	parent, root      digest
	edits             []preparedEdit
	size              int
	reads             []observedNode
	staged            map[digest]node
	retired           map[digest]struct{}
}

// Prepare computes Preview and optionally keeps its authenticated inputs
// and private output for the next write transaction.
func (r *Resident) Prepare(tx *bolt.Tx, changes map[string][]byte) (digest, *Prepared, error) {
	if r == nil || tx == nil || tx.DB() == nil || tx.Writable() || len(changes) > maxPreparedEdits {
		root, err := r.Preview(tx, changes)
		return root, nil, err
	}
	p := &Prepared{
		owner: r, version: r.version, snapshot: tx.ID(), parent: r.root,
		edits: make([]preparedEdit, 0, len(changes)),
		reads: make([]observedNode, 0, 10*len(changes)),
	}
	root, err := r.updateRoot(tx, changes, false, p)
	if err != nil || p.owner == nil {
		return root, nil, err
	}
	return root, p, nil
}

// Include every authenticated resident read, even an unchanged sibling
// promoted by a deletion. Staged nodes were derived inside the batch.
func (p *Prepared) observe(id digest, n node) {
	if len(p.reads) == maxPreparedReads {
		p.owner = nil
	}
	if p.owner != nil {
		p.reads = append(p.reads, observedNode{id, n})
	}
}

func (p *Prepared) record(key, before, after []byte) {
	if p.owner == nil {
		return
	}
	p.size += len(key) + len(before) + len(after)
	if p.size > maxPreparedBytes {
		p.owner = nil
		return
	}
	p.edits = append(p.edits, preparedEdit{bytes.Clone(key), bytes.Clone(before), bytes.Clone(after)})
}

func (p *Prepared) matches(r *Resident, tx *bolt.Tx, changes map[string][]byte) bool {
	if p == nil || r == nil || p.owner != r || p.version != r.version || len(p.edits) != len(changes) ||
		tx == nil || !tx.Writable() || tx.DB() == nil || tx.ID() != p.snapshot+1 {
		return false
	}
	root, _, err := r.openIndex(tx)
	if err != nil || root != p.parent {
		return false
	}
	// One cursor checks all sorted inputs before the first mutation. A
	// matching key with a nil value can be a bucket, never an absence.
	cursor := tx.Bucket(records).Cursor()
	for _, e := range p.edits {
		v, ok := changes[string(e.key)]
		if !ok || (v == nil) != (e.after == nil) || !bytes.Equal(v, e.after) {
			return false
		}
		key, value := cursor.Seek(e.key)
		if bytes.Equal(key, e.key) {
			if value == nil || e.before == nil || !bytes.Equal(value, e.before) {
				return false
			}
		} else if e.before != nil {
			return false
		}
	}
	// Compare complete node values against the authenticated preimages,
	// including fields that would be lost when encoding a malformed node.
	for _, read := range p.reads {
		if n, ok := r.index[read.id]; !ok || n != read.n {
			return false
		}
	}
	return true
}

// ApplyPrepared has the same contract as Apply. On any mismatch, start
// the ordinary ordered traversal before writing anything. Never retry a
// failed write or publish changes before the commit callback.
func (r *Resident) ApplyPrepared(tx *bolt.Tx, changes map[string][]byte, p *Prepared) (digest, error) {
	if !p.matches(r, tx, changes) {
		return r.Apply(tx, changes)
	}
	data := tx.Bucket(records)
	for _, e := range p.edits {
		if err := writeRecord(data, e.key, e.after); err != nil {
			return digest{}, err
		}
	}
	return r.finish(tx, p.root, p.staged, p.retired)
}
