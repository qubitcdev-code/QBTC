package qledger

import (
	"bytes"
	"os"
	"syscall"
	"testing"
)

func TestJournalReadHintBounds(t *testing.T) {
	page := os.Getpagesize()
	mapped, err := syscall.Mmap(-1, 0, maxSnapshotRow+rowOverhead+page,
		syscall.PROT_READ, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := syscall.Munmap(mapped); err != nil {
			t.Error(err)
		}
	}()
	for _, tc := range []struct {
		offset, size, first, pages int
		packed                     bool
	}{
		{0, 0, 0, 0, false},
		{0, page - 1, 0, 0, true},
		{0, page, 0, 1, true},
		{1, page, 0, 0, false},
		{1, 2*page - 2, 0, 0, true},
		{1, 2*page - 1, page, 1, true},
		{page - 1, 3 * page, page, 2, false},
		{page, 2 * page, page, 2, false},
		{0, maxSnapshotRow, 0, maxSnapshotRow / page, false},
		{0, maxSnapshotRow + 1, 0, 0, false},
		{0, maxSnapshotRow + rowOverhead, 0, (maxSnapshotRow + rowOverhead) / page, true},
		{0, maxSnapshotRow + rowOverhead + 1, 0, 0, true},
	} {
		disk := mapped[tc.offset : tc.offset+tc.size]
		got := journalPages(disk, tc.packed)
		if len(got) != tc.pages*page || cap(got) != len(got) ||
			(len(got) != 0 && &got[0] != &mapped[tc.first]) {
			t.Fatalf("wrong page range for %+v, got length %d", tc, len(got))
		}
		hintJournalRead(disk, tc.packed)
	}
	if !bytes.Equal(mapped, make([]byte, len(mapped))) {
		t.Fatal("read hint modified the row")
	}
}
