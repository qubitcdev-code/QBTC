package qledger

import (
	"os"
	"syscall"
	"unsafe"
)

// bbolt maps the database for random access. Large values may still
// contain dozens of consecutive pages. Request only pages inside this
// borrowed value while the scanner owns the read transaction.
func hintJournalRead(disk []byte, packed bool) {
	if pages := journalPages(disk, packed); len(pages) != 0 {
		// This is only a hint. A refusal must not change the scan result.
		_ = syscall.Madvise(pages, syscall.MADV_WILLNEED)
	}
}

func journalPages(disk []byte, packed bool) []byte {
	page := os.Getpagesize()
	limit := maxSnapshotRow
	if packed {
		limit += rowOverhead
	}
	if len(disk) < page || len(disk) > limit {
		return nil
	}
	// Use the address only to compute alignment. All memory access is
	// through the original slice, with both endpoints rounded inward.
	addr := uintptr(unsafe.Pointer(unsafe.SliceData(disk)))
	start := int(-addr % uintptr(page))
	n := (len(disk) - start) / page * page
	if n == 0 {
		return nil
	}
	return disk[start : start+n : start+n]
}
