package qledger

import (
	"bytes"
	"sync"

	bolt "go.etcd.io/bbolt"
)

// Both cursors belong to the same read transaction. Only the scanner
// advances them. The decoded block can borrow bytes from the row.
type replayScan struct {
	rows               journalRows
	journal, decisions *bolt.Cursor
	hint               bool
}

func (r replayScan) walk(first int64, apply func(Block, []byte) error) error {
	h := first
	for k, direct := r.journal.Next(); k != nil; k, direct = r.journal.Next() {
		if h < 1 || !bytes.Equal(k, heightKey(h)) {
			return errStore
		}
		disk, err := r.rows.raw(k, direct)
		if err != nil {
			return err
		}
		if r.hint {
			hintJournalRead(disk, r.rows.packed)
		}
		v, err := r.rows.decode(disk)
		if err != nil {
			return err
		}
		if r.decisions != nil {
			if err := nextDecision(r.decisions, k, v); err != nil {
				return err
			}
		}
		block, err := decodeBlock(h, v[64:])
		if err != nil {
			return err
		}
		if err := apply(block, v); err != nil {
			return err
		}
		h++
	}
	return nil
}

// Only full resident replay can execute without touching the transaction.
// Overlap one read with execution. Join before the caller can touch the
// cursors again or release the mapping, even if execution fails early.
func (r replayScan) readAhead(first int64, apply func(Block, []byte) error) error {
	type entry struct {
		block Block
		row   []byte
	}
	rows := make(chan entry)
	stop := make(chan struct{})
	var reader sync.WaitGroup
	var readErr error
	r.hint = true
	reader.Go(func() {
		defer close(rows)
		readErr = r.walk(first, func(b Block, row []byte) error {
			select {
			case rows <- entry{b, row}:
				return nil
			case <-stop:
				return errStore
			}
		})
	})
	defer reader.Wait()
	defer close(stop)
	for next := range rows {
		if err := apply(next.block, next.row); err != nil {
			return err
		}
	}
	// Closing rows publishes the scan result after all earlier blocks.
	return readErr
}
