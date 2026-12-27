package qledger

import (
	"bytes"
	"sync"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

// Both cursors belong to the same read transaction. Only the scanner
// advances them. The decoded block can borrow bytes from the row.
type replayScan struct {
	rows               journalRows
	journal, decisions *bolt.Cursor
	buffers            *[2][]byte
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
		if r.buffers != nil {
			hintJournalRead(disk, r.rows.packed)
		}
		var v []byte
		if r.buffers != nil && r.rows.packed {
			v, err = unpackRowInto(disk, &r.buffers[h&1])
		} else {
			v, err = r.rows.decode(disk)
		}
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
// On success return a detached copy of the last row, or nil for no rows.
func (r replayScan) readAhead(first int64, parent utxo.Hash, apply func(Block, []byte, utxo.Hash) error) ([]byte, error) {
	type entry struct {
		block Block
		row   []byte
		chain utxo.Hash
	}
	// Receiving h+1 follows apply(h). The unbuffered send of h+1 must
	// complete before the reader can reuse h's slot for h+2. Callbacks
	// may borrow the current row only through return.
	rows := make(chan entry)
	stop := make(chan struct{})
	var reader sync.WaitGroup
	// Only a completed walk may report a successful scan.
	readErr := errStore
	r.buffers = new([2][]byte)
	reader.Go(func() {
		defer close(rows)
		readErr = r.walk(first, func(b Block, row []byte) error {
			// Compute the link while the previous block executes. A stored
			// parent is never trusted. Execution checks this row's root
			// and both prefix fields before taking another entry.
			parent = journalChain(parent, utxo.Hash(row[:32]), b.Height, row[64:])
			select {
			case rows <- entry{block: b, row: row, chain: parent}:
				return nil
			case <-stop:
				return errStore
			}
		})
	})
	defer reader.Wait()
	defer close(stop)
	var last []byte
	for next := range rows {
		if err := apply(next.block, next.row, next.chain); err != nil {
			return nil, err
		}
		last = next.row
	}
	// Closing rows publishes the scan result. After a successful walk
	// the last slot cannot be reused and borrowed pages are still live.
	if readErr != nil {
		return nil, readErr
	}
	return bytes.Clone(last), nil
}
