package qledger

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"

	"github.com/klauspost/compress/s2"
	bolt "go.etcd.io/bbolt"
)

var (
	journalPrefix = []byte("QNR2/journal/")
	journal       = []byte("QNR2/journal/1")
	packedJournal = []byte("QNR2/journal/2")
	heightJournal = []byte("QNR2/journal/3")
	heightRow     = []byte("row")
)

type journalRows struct {
	*bolt.Bucket
	packed, byHeight bool
}

// A prefix seek catches unknown and competing versions even on a live
// store. Portable restores always use the original journal.
func journalFor(tx *bolt.Tx) (journalRows, error) {
	cursor := tx.Cursor()
	name, _ := cursor.Seek(journalPrefix)
	if !bytes.HasPrefix(name, journalPrefix) {
		return journalRows{}, errStore
	}
	if extra, _ := cursor.Next(); bytes.HasPrefix(extra, journalPrefix) {
		return journalRows{}, errStore
	}
	b := tx.Bucket(name)
	if b == nil {
		return journalRows{}, errStore
	}
	switch {
	case bytes.Equal(name, journal):
		return journalRows{Bucket: b}, nil
	case bytes.Equal(name, packedJournal), bytes.Equal(name, heightJournal):
		if tx.Bucket(snapshotBucket) != nil {
			return journalRows{}, errStore
		}
		return journalRows{Bucket: b, packed: true, byHeight: bytes.Equal(name, heightJournal)}, nil
	default:
		return journalRows{}, errStore
	}
}

// Genesis stays a direct value in every layout. In version 3 the
// positive-height slots must be buckets with exactly one direct value.
// The returned bytes belong to the transaction, like Bucket.Get.
func (j journalRows) raw(key, direct []byte) ([]byte, error) {
	if !j.byHeight || bytes.Equal(key, heightKey(0)) {
		if direct == nil {
			return nil, errStore
		}
		return direct, nil
	}
	if direct != nil {
		return nil, errStore
	}
	child := j.Bucket.Bucket(key)
	if child == nil {
		return nil, errStore
	}
	cursor := child.Cursor()
	k, value := cursor.First()
	if !bytes.Equal(k, heightRow) || value == nil {
		return nil, errStore
	}
	if extra, _ := cursor.Next(); extra != nil {
		return nil, errStore
	}
	return value, nil
}

func (j journalRows) last(cursor *bolt.Cursor, height int64) ([]byte, error) {
	key, direct := cursor.Last()
	if !bytes.Equal(key, heightKey(height)) {
		return nil, errStore
	}
	return j.raw(key, direct)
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
	key := heightKey(h)
	raw, err := j.raw(key, j.Get(key))
	if err != nil {
		return nil, err
	}
	if h == 0 {
		if len(raw) != 96 {
			return nil, errStore
		}
		return raw, nil
	}
	return j.decode(raw)
}

func (j journalRows) appendRow(h int64, data []byte) error {
	if h < 1 {
		return errStore
	}
	key := heightKey(h)
	if !j.byHeight {
		return j.Put(key, data)
	}
	child, err := j.CreateBucket(key)
	if err != nil {
		return err
	}
	return child.Put(heightRow, data)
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
	return j.appendRow(c.state.height, c.diskRow())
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
	return j.appendRow(c.state.height, c.diskRow())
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
	return unpackRowInto(data, nil)
}

// slot belongs to a single resident reader. A literal always stays borrowed.
func unpackRowInto(data []byte, slot *[]byte) ([]byte, error) {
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
		var dst []byte
		if slot != nil {
			dst = *slot
		}
		row, err := s2.Decode(dst, payload)
		if err != nil || len(row) != int(n) {
			return nil, errStore
		}
		if slot != nil {
			// The decoder owns this output or reused the previous private buffer.
			// Borrowed literals never enter the decode slots.
			*slot = row[:0]
		}
		return row[:len(row):len(row)], nil
	default:
		return nil, errStore
	}
}
