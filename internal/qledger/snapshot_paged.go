package qledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

const (
	snapshotMagicV3 = "QNR2/SNAPSHOT/3\x00"
	pagedPrefixSize = len(snapshotMagicV3) + 8
	idsPerPage      = 32768
	idPageSize      = idsPerPage * 32
	maxIDPages      = 64
	maxPagedIDs     = idsPerPage * maxIDPages
	maxPagedSize    = maxSnapshotSize + maxIDPages*idPageSize
)

var errPagedCapacity = errors.New("QNR2 snapshot exceeds the base, live coin or permanent ID page limit")
var pagedKey = []byte("paged")

// A portable file is the base followed by all pages in order. A legacy
// file consists only of the base. Never accept a second framing inside it.
type snapshotParts struct {
	base  []byte
	pages [][]byte
}

func pagedLayout(header []byte) (base, ids int, err error) {
	if len(header) < pagedPrefixSize || string(header[:16]) != snapshotMagicV3 {
		return 0, 0, errSnapshot
	}
	size, count := le.Uint32(header[16:20]), le.Uint32(header[20:24])
	if size < uint32(pagedPrefixSize) || size > maxSnapshotSize || count == 0 || count > maxPagedIDs {
		return 0, 0, errSnapshot
	}
	return int(size), int(count), nil
}

func splitSnapshot(raw []byte) (snapshotParts, error) {
	if bytes.HasPrefix(raw, []byte(snapshotMagicV3)) {
		base, ids, err := pagedLayout(raw)
		if err != nil || len(raw) != base+ids*32 {
			return snapshotParts{}, errSnapshot
		}
		p := snapshotParts{base: raw[:base:base]}
		for rest := raw[base:]; len(rest) > 0; {
			n := min(idPageSize, len(rest))
			p.pages = append(p.pages, rest[:n:n])
			rest = rest[n:]
		}
		return p, nil
	}
	if len(raw) == 0 || len(raw) > maxSnapshotSize {
		return snapshotParts{}, errSnapshot
	}
	return snapshotParts{base: raw}, nil
}

// Check page boundaries before hashing or using borrowed database values.
// The same bytes split at different offsets must never be accepted.
func (p snapshotParts) validate() error {
	if len(p.base) < len(snapshotMagic) || len(p.base) > maxSnapshotSize {
		return errSnapshot
	}
	switch string(p.base[:len(snapshotMagic)]) {
	case snapshotMagic, snapshotMagicV2:
		if len(p.pages) != 0 {
			return errSnapshot
		}
	case snapshotMagicV3:
		base, ids, err := pagedLayout(p.base)
		if err != nil || base != len(p.base) || len(p.pages) != (ids+idsPerPage-1)/idsPerPage {
			return errSnapshot
		}
		for _, page := range p.pages {
			if len(page) != min(ids, idsPerPage)*32 {
				return errSnapshot
			}
			ids -= len(page) / 32
		}
	default:
		return errSnapshot
	}
	return nil
}

func (p snapshotParts) write(w io.Writer) error {
	if _, err := w.Write(p.base); err != nil {
		return err
	}
	for _, page := range p.pages {
		if _, err := w.Write(page); err != nil {
			return err
		}
	}
	return nil
}

func (p snapshotParts) digest() utxo.Hash {
	h := sha256.New()
	_ = p.write(h) // hash.Hash always accepts the entire input.
	return utxo.Hash(h.Sum(nil))
}

func pageKey(i int) []byte {
	return binary.BigEndian.AppendUint32([]byte{'P'}, uint32(i))
}

func (p snapshotParts) store(b *bolt.Bucket) error {
	if len(p.pages) == 0 {
		return b.Put(snapshotKey, p.base)
	}
	if err := b.Put(pagedKey, p.base); err != nil {
		return err
	}
	for i, page := range p.pages {
		if err := b.Put(pageKey(i), page); err != nil {
			return err
		}
	}
	return nil
}

// Borrow values only inside the caller's read transaction. The bucket
// itself remains an incompatible-profile marker for full-history opens.
func storedParts(b *bolt.Bucket) (snapshotParts, error) {
	if b == nil {
		return snapshotParts{}, errSnapshot
	}
	c := b.Cursor()
	k, v := c.First()
	var p snapshotParts
	// Page keys sort before the lowercase base key.
	for len(k) > 0 && k[0] == 'P' {
		if len(p.pages) >= maxIDPages || !bytes.Equal(k, pageKey(len(p.pages))) || len(v) == 0 || len(v) > idPageSize {
			return snapshotParts{}, errSnapshot
		}
		p.pages = append(p.pages, v)
		k, v = c.Next()
	}
	if (len(p.pages) == 0 && !bytes.Equal(k, snapshotKey)) || (len(p.pages) > 0 && !bytes.Equal(k, pagedKey)) {
		return snapshotParts{}, errSnapshot
	}
	p.base = v
	if k, _ = c.Next(); k != nil {
		return snapshotParts{}, errSnapshot
	}
	if err := p.validate(); err != nil {
		return snapshotParts{}, err
	}
	return p, nil
}

// The caller has already checked the page layout. Synthesize I keys on
// demand. Like a tree scan, visit may only borrow a key until it returns.
func (s *snapshotData) walk(visit func([]byte, []byte) error) error {
	if len(s.pages) == 0 {
		return walkSnapshot(s.leaves, visit)
	}
	n, err := s.recordCount()
	if err != nil {
		return err
	}
	if err := walkRecords(s.leaves[4:], n-s.idCount(), true, visit); err != nil {
		return err
	}
	var key [33]byte
	key[0] = 'I'
	one := []byte{1}
	var prev []byte
	for _, page := range s.pages {
		for len(page) > 0 {
			id := page[:32]
			if prev != nil && bytes.Compare(prev, id) >= 0 {
				return errSnapshot
			}
			copy(key[1:], id)
			if err := visit(key[:], one); err != nil {
				return err
			}
			prev = id
			page = page[32:]
		}
	}
	return nil
}

func (s *snapshotData) idCount() int {
	if len(s.pages) == 0 {
		return 0
	}
	return (len(s.pages)-1)*idsPerPage + len(s.pages[len(s.pages)-1])/32
}

func (s *snapshotData) recordCount() (int, error) {
	if len(s.pages) == 0 {
		return snapshotRecordCount(s.leaves)
	}
	if len(s.leaves) < 4 {
		return 0, errSnapshot
	}
	n := le.Uint32(s.leaves)
	ids := uint32(s.idCount())
	if n <= ids || n-ids > maxSnapshotCoins+1 || len(s.leaves) != 4+1+stateHeaderSize+int(n-ids-1)*(37+coinSize) {
		return 0, errSnapshot
	}
	return int(n), nil
}
