package qledger

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"

	"github.com/klauspost/compress/s2"
	bolt "go.etcd.io/bbolt"
)

var packedJournal = []byte("QNR2/journal/2")

type journalRows struct {
	*bolt.Bucket
	packed bool
}

// Choose exactly one layout. Portable restores always use the original
// journal. The genesis row is identical in both buckets.
func journalFor(tx *bolt.Tx) (journalRows, error) {
	plain, packed := tx.Bucket(journal), tx.Bucket(packedJournal)
	switch {
	case plain != nil && packed == nil:
		return journalRows{plain, false}, nil
	case plain == nil && packed != nil && tx.Bucket(snapshotBucket) == nil:
		return journalRows{packed, true}, nil
	default:
		return journalRows{}, errStore
	}
}

func (j journalRows) decode(data []byte) ([]byte, error) {
	if !j.packed {
		if len(data) < 64 || len(data) > maxSnapshotRow {
			return nil, errStore
		}
		return data, nil
	}
	return unpackRow(data)
}

func (j journalRows) read(h int64) ([]byte, error) {
	raw := j.Get(heightKey(h))
	if h == 0 {
		if len(raw) != 96 {
			return nil, errStore
		}
		return raw, nil
	}
	return j.decode(raw)
}

func (c *checkpoint) diskRow() []byte {
	if c.encoded != nil {
		return c.encoded
	}
	return c.row
}

// ABCI previews already own the exact bytes to publish. Reject any
// disagreement with the durable layout before writing the pending row.
func (c *checkpoint) writePrepared(tx *bolt.Tx) error {
	j, err := journalFor(tx)
	if err != nil || j.packed != (c.encoded != nil) {
		return errStore
	}
	return j.Put(heightKey(c.state.height), c.diskRow())
}

// Keep the exact bytes given to bbolt. Recompressing a row later could
// produce a different representation of the same execution inputs.
func (c *checkpoint) writeJournal(tx *bolt.Tx) error {
	j, err := journalFor(tx)
	if err != nil {
		return err
	}
	if j.packed {
		c.encoded, err = packRow(c.row)
		if err != nil {
			return err
		}
	}
	return j.Put(heightKey(c.state.height), c.diskRow())
}

const (
	rowLiteral  byte = 0
	rowS2       byte = 2
	rowHeader        = 5
	rowOverhead      = rowHeader + 4
)

var rowCRC = crc32.MakeTable(crc32.Castagnoli)

func packRow(row []byte) ([]byte, error) {
	if len(row) < 64 || len(row) > maxSnapshotRow {
		return nil, errStore
	}
	// Empty blocks and small records do not need a compression attempt.
	const threshold = 4096
	size := len(row)
	if len(row) >= threshold {
		size = s2.MaxEncodedLen(len(row))
	}
	data := make([]byte, rowHeader, rowOverhead+size)
	binary.BigEndian.PutUint32(data[1:], uint32(len(row)))
	payload := row
	if len(row) >= threshold {
		if block := s2.Encode(data[rowHeader:], row); len(block) < len(row) {
			data[0] = rowS2
			payload = block
		}
	}
	data = append(data, payload...)
	return binary.BigEndian.AppendUint32(data, crc32.Checksum(data, rowCRC)), nil
}

func unpackRow(data []byte) ([]byte, error) {
	if len(data) <= rowOverhead || len(data) > maxSnapshotRow+rowOverhead {
		return nil, errStore
	}
	n := binary.BigEndian.Uint32(data[1:rowHeader])
	end := len(data) - 4
	if n < 64 || n > maxSnapshotRow || crc32.Checksum(data[:end], rowCRC) != binary.BigEndian.Uint32(data[end:]) {
		return nil, errStore
	}
	payload := data[rowHeader:end]
	switch data[0] {
	case rowLiteral:
		if len(payload) != int(n) {
			return nil, errStore
		}
		return payload, nil
	case rowS2:
		// S2 allocates according to the block's own length prefix. Match
		// that prefix to the bounded outer size before invoking Decode.
		if len(payload) >= int(n) || !bytes.HasPrefix(payload, binary.AppendUvarint(nil, uint64(n))) {
			return nil, errStore
		}
		row, err := s2.Decode(nil, payload)
		if err != nil || len(row) != int(n) {
			return nil, errStore
		}
		return row, nil
	default:
		return nil, errStore
	}
}
