package qtree

import (
	"bytes"
	"errors"
	"slices"

	bolt "go.etcd.io/bbolt"
)

const snapshotBatchSize = 4096

// ErrSnapshotRoot distinguishes a mismatched commitment from a storage error.
var ErrSnapshotRoot = errors.New("snapshot records do not match the expected root")

// RebuildSnapshot is for a private, empty database under exclusive ownership.
// Discard it on any error. The caller must audit the stored tree and state
// before publishing or using the database.
func RebuildSnapshot(db *bolt.DB, count int, scan snapshotScan, want digest) error {
	if db == nil {
		return corrupt
	}
	w := snapshotWriter{update: db.Update}
	return w.build(count, scan, want)
}

// RebuildPagedSnapshot has the same staging and audit requirements as
// RebuildSnapshot, with the larger budgets reserved for paged imports.
func RebuildPagedSnapshot(db *bolt.DB, count int, scan snapshotScan, want digest) error {
	if db == nil {
		return corrupt
	}
	w := snapshotWriter{update: db.Update}
	return w.buildWithLimits(count, scan, want, pagedLimits())
}

type snapshotRow struct {
	key, value []byte
}

type snapshotWriter struct {
	update func(func(*bolt.Tx) error) error
	rows   []snapshotRow
}

func (w *snapshotWriter) build(count int, scan snapshotScan, want digest) error {
	return w.buildWithLimits(count, scan, want, snapshotLimits{records: legacySnapshotRecords, rawBytes: 32 << 20})
}

func (w *snapshotWriter) buildWithLimits(count int, scan snapshotScan, want digest, limits snapshotLimits) error {
	if err := w.update(func(tx *bolt.Tx) error {
		if k, _ := tx.Cursor().First(); k != nil {
			return corrupt
		}
		if err := InitPaths(tx); err != nil {
			return err
		}
		// An interruption must not leave a partial tree with a valid empty root.
		return tx.Bucket(meta).Delete(rootKey)
	}); err != nil {
		return err
	}

	leaves, err := limits.leaves(count, scan, func(k, v []byte) error {
		// The scanner may reuse either buffer before the transaction commits.
		return w.add(records, bytes.Clone(k), bytes.Clone(v))
	})
	if err != nil {
		return err
	}
	if err := w.flush(records); err != nil {
		return err
	}

	root, err := reconstruct(leaves, func(n node, bits int, _ digest) error {
		return w.add(paths, []byte(incoming(n.path, bits)), n.encode())
	})
	if err != nil {
		return err
	}
	if root != want {
		return ErrSnapshotRoot
	}
	if err := w.flush(paths); err != nil {
		return err
	}
	return w.update(func(tx *bolt.Tx) error {
		return tx.Bucket(meta).Put(rootKey, root[:])
	})
}

func (w *snapshotWriter) add(bucket, key, value []byte) error {
	w.rows = append(w.rows, snapshotRow{key, value})
	if len(w.rows) == snapshotBatchSize {
		return w.flush(bucket)
	}
	return nil
}

func (w *snapshotWriter) flush(name []byte) error {
	if len(w.rows) == 0 {
		return nil
	}
	// Raw records arrive in order. Postorder traversal keeps nearby paths
	// together, but a parent can sort before its children.
	if bytes.Equal(name, paths) {
		slices.SortFunc(w.rows, func(a, b snapshotRow) int {
			return bytes.Compare(a.key, b.key)
		})
	}
	err := w.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(name)
		b.FillPercent = 0.9
		for _, row := range w.rows {
			if err := b.Put(row.key, row.value); err != nil {
				return err
			}
		}
		return nil
	})
	clear(w.rows)
	w.rows = w.rows[:0]
	return err
}
