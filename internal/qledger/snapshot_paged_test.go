package qledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/cometbft/cometbft/types"
	bolt "go.etcd.io/bbolt"
)

func TestPagedSnapshotCompatibility(t *testing.T) {
	f := makeWallet(t)
	raw, _ := appProfile(t)
	for _, block := range []*types.Block{f.current, f.successor} {
		dir := t.TempDir()
		h := block.Height - 1
		header := f.signed(t, block, types.BlockIDFlagCommit)
		file := filepath.Join(dir, "paged")
		legacy := file + ".legacy"
		original, err := f.app.ExportSnapshot(legacy, header)
		appMust(t, err)
		pin, err := f.app.ExportPagedSnapshot(file, header)
		appMust(t, err)
		if _, err := f.app.ExportPagedSnapshot(file, header); !errors.Is(err, os.ErrExist) {
			t.Fatal("overwrote existing snapshot", err)
		}
		base, err := os.ReadFile(legacy)
		appMust(t, err)
		data, err := os.ReadFile(file)
		appMust(t, err)
		n := le.Uint32(data[16:])
		ids := le.Uint32(data[20:])
		if string(data[:16]) != "QNR2/SNAPSHOT/3\x00" || int(n+ids*32) != len(data) || sha256.Sum256(data) != pin || pin == original {
			t.Fatal("wrong page framing")
		}
		// Expand the packed suffix independently of the loader.
		back := append([]byte(snapshotMagic), data[24:n]...)
		for i := n; i < uint32(len(data)); i += 32 {
			back = append(back, 'I')
			back = append(back, data[i:i+32]...)
			back = append(back, 1)
		}
		if !bytes.Equal(base, back) {
			t.Fatal("changed historical record or header")
		}
		r := inspectFixture(t, ledgerManifest(t), file, pin)
		if r.IDPages != 1 || r.IDs != int(ids) || r.MaxIDs != 2097152 || r.RemainingIDs == nil || *r.RemainingIDs != 2097152-int(ids) ||
			r.Height != h || r.Version != 3 || r.Bytes != len(data) || r.MaxBytes != 96<<20 || r.RemainingBytes != 96<<20-len(data) {
			t.Fatal("invalid paged inspection", r)
		}
		db := file + ".db"
		appMust(t, RestoreSnapshot(db, raw, file, pin))
		if _, err := OpenApplication(db, raw); err == nil {
			t.Fatal("opened paged data as full history", h)
		}
		if _, err := OpenSnapshotApplication(db, raw, original); err == nil {
			t.Fatal("accepted legacy digest", h)
		}
		a := openRestored(t, db, pin)
		again, err := a.ExportSnapshot(legacy+".again", header)
		appMust(t, err)
		if again != original {
			t.Fatal("default writer inherited the source format")
		}
		if h == 1 {
			_, err := a.FinalizeBlock(t.Context(), signedRequest(t, a, block))
			appMust(t, err)
			_, err = a.Commit(t.Context(), nil)
			appMust(t, err)
		}
		matchApplications(t, f.app, a)
		appMust(t, a.Close())
		matchApplications(t, f.app, openRestored(t, db, pin))
	}
}

func TestPagedSnapshotRejectsChangedData(t *testing.T) {
	f := makeWallet(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "source")
	pin, err := f.app.ExportPagedSnapshot(file, f.signed(t, f.successor, types.BlockIDFlagCommit))
	appMust(t, err)
	source, err := os.ReadFile(file)
	appMust(t, err)
	engine, _ := appProfile(t)
	manifest := ledgerManifest(t)
	at := int(le.Uint32(source[16:]))
	for _, name := range []string{"wrong pin", "legacy marker", "short prefix", "short base", "large base", "zero IDs", "excess IDs", "count", "truncated", "trailing", "duplicate", "reordered", "changed ID", "missing ID", "extra ID", "coin reference"} {
		t.Run(name, func(t *testing.T) {
			b := bytes.Clone(source)
			count := at - 421 - 2*94 - 4
			switch name {
			case "legacy marker":
				b[14] = '2'
			case "short prefix":
				b = b[:23]
			case "short base":
				le.PutUint32(b[16:], uint32(at-1))
			case "large base":
				le.PutUint32(b[16:], maxSnapshotSize+1)
			case "zero IDs":
				le.PutUint32(b[20:], 0)
			case "excess IDs":
				le.PutUint32(b[20:], maxPagedIDs+1)
			case "count":
				le.PutUint32(b[count:], 0xffffffff)
			case "truncated":
				b = b[:len(b)-1]
			case "trailing":
				b = append(b, 0)
			case "duplicate":
				copy(b[at+32:], b[at:at+32])
			case "reordered":
				for i := range 32 {
					b[at+i], b[at+32+i] = b[at+32+i], b[at+i]
				}
			case "changed ID":
				b[len(b)-1] ^= 1
			case "missing ID":
				le.PutUint32(b[20:], 4)
				le.PutUint32(b[count:], 7)
				b = b[:len(b)-32]
			case "extra ID":
				le.PutUint32(b[20:], 6)
				le.PutUint32(b[count:], 9)
				b = append(b, bytes.Repeat([]byte{255}, 32)...)
			case "coin reference":
				b[count+5+31] ^= 1
			}
			sum := sha256.Sum256(b)
			if name == "wrong pin" {
				sum = pin
				sum[0] ^= 1
			}
			in := filepath.Join(t.TempDir(), "bad")
			appMust(t, os.WriteFile(in, b, 0600))
			if s, err := ReadSnapshot(in, manifest, sum); err == nil || s != nil {
				t.Fatal("read invalid snapshot")
			}
			out := in + ".db"
			if err := RestoreSnapshot(out, engine, in, sum); err == nil {
				t.Fatal("restored invalid snapshot")
			}
			files, err := os.ReadDir(filepath.Dir(in))
			if err != nil || len(files) != 1 || files[0].Name() != "bad" {
				t.Fatal("left partial state", err)
			}
		})
	}
}

func TestPagedSnapshotPageBoundaries(t *testing.T) {
	// Exact and short pages. The last ID on page zero and first ID on
	// page one must be strictly ordered, including across scanner batches.
	page, tail := make([]byte, idPageSize), make([]byte, 32)
	for i := range idsPerPage {
		binary.BigEndian.PutUint32(page[i*32+28:], uint32(i))
	}
	binary.BigEndian.PutUint32(tail[28:], idsPerPage)
	s := snapshotData{leaves: make([]byte, 4+1+stateHeaderSize), pages: [][]byte{page, tail}}
	le.PutUint32(s.leaves, idsPerPage+2)
	s.leaves[4] = 'H'
	total := 0
	visit := func(k, v []byte) error {
		if k[0] == 'I' {
			if len(k) != 33 || !bytes.Equal(v, []byte{1}) || int(binary.BigEndian.Uint32(k[29:])) != total {
				t.Fatal("unexpected record")
			}
			total++
		}
		return nil
	}
	appMust(t, s.walk(visit))
	if total != idsPerPage+1 {
		t.Fatal("incomplete cross-page scan")
	}
	binary.BigEndian.PutUint32(tail[28:], idsPerPage-1)
	if err := s.walk(func([]byte, []byte) error { return nil }); err == nil {
		t.Fatal("accepted duplicate across pages")
	}
	binary.BigEndian.PutUint32(tail[28:], 1)
	if err := s.walk(func([]byte, []byte) error { return nil }); err == nil {
		t.Fatal("accepted decreasing IDs across pages")
	}
	// Check the exact maximum without allocating 64 identical pages.
	header := make([]byte, pagedPrefixSize)
	copy(header, snapshotMagicV3)
	le.PutUint32(header[16:], uint32(len(header)))
	le.PutUint32(header[20:], maxPagedIDs)
	parts := snapshotParts{base: header}
	for range maxIDPages {
		parts.pages = append(parts.pages, page)
	}
	appMust(t, parts.validate())
	parts.pages = append(parts.pages, tail)
	le.PutUint32(header[20:], maxPagedIDs+1)
	if parts.validate() == nil {
		t.Fatal("accepted a 65th page")
	}
	for _, ids := range []int64{1, idsPerPage - 1, idsPerPage, idsPerPage + 1, maxPagedIDs, maxPagedIDs + 1} {
		r, err := (snapshotCounts{ids: ids, coins: maxSnapshotCoins}).size(1, 64, true)
		appMust(t, err)
		if r.RequiredBytes != 164+8+1+64+421+94*maxSnapshotCoins+32*ids || !r.FitsBytes || !r.FitsCoins || r.FitsIDs == nil ||
			*r.FitsIDs != (ids <= maxPagedIDs) || (r.Version == 3) != *r.FitsIDs {
			t.Fatal("wrong ID bound", r)
		}
	}
	r, err := (snapshotCounts{ids: 1, coins: maxSnapshotCoins + 1}).size(1, 64, true)
	appMust(t, err)
	if r.FitsCoins || r.Version != 0 {
		t.Fatal("raised live coin budget")
	}
}

func TestPagedSnapshotStoredPages(t *testing.T) {
	// Distinct page boundaries are mandatory even with the same file pin.
	base := make([]byte, pagedPrefixSize)
	copy(base, snapshotMagicV3)
	le.PutUint32(base[16:], uint32(len(base)))
	le.PutUint32(base[20:], idsPerPage+1)
	parts := snapshotParts{base: base, pages: [][]byte{make([]byte, idPageSize), make([]byte, 32)}}
	pin := parts.digest()
	db, err := bolt.Open(filepath.Join(t.TempDir(), "db"), 0600, nil)
	appMust(t, err)
	defer db.Close()
	for _, name := range []string{"valid", "gap", "extra", "mixed", "short", "same bytes", "nested", "wrong digest"} {
		t.Run(name, func(t *testing.T) {
			tx, err := db.Begin(true)
			appMust(t, err)
			defer tx.Rollback()
			b, err := tx.CreateBucket(snapshotBucket)
			appMust(t, err)
			appMust(t, parts.store(b))
			switch name {
			case "gap":
				appMust(t, b.Delete(pageKey(0)))
			case "extra":
				appMust(t, b.Put(pageKey(2), []byte{1}))
			case "mixed":
				appMust(t, b.Put(snapshotKey, parts.base))
			case "short":
				appMust(t, b.Put(pageKey(1), []byte{1}))
			case "same bytes":
				appMust(t, b.Put(pageKey(0), parts.pages[0][:idPageSize-32]))
				appMust(t, b.Put(pageKey(1), make([]byte, 64)))
			case "nested":
				appMust(t, b.Delete(pageKey(1)))
				_, err = b.CreateBucket(pageKey(1))
				appMust(t, err)
			case "wrong digest":
				appMust(t, b.Put(pageKey(1), bytes.Repeat([]byte{2}, 32)))
			}
			err = verifyProfile(tx, pin)
			if (err == nil) != (name == "valid") {
				t.Fatal("wrong profile result", err)
			}
			if err == nil {
				actual, err := storedParts(b)
				appMust(t, err)
				if !reflect.DeepEqual(parts, actual) {
					t.Fatal("lost bytes")
				}
			}
		})
	}
}
