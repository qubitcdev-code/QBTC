package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cometbft/cometbft/consensus"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
)

var errWAL = errors.New("uncertain QNR2 consensus WAL history")

// The live engine owns rotation. On restart, and only while holding the
// ledger lock, remove complete sealed files older than the recovery suffix.
func trimWAL(head string, height int64) (int, error) {
	if height < 1 {
		return 0, nil
	}
	dir := filepath.Dir(head)
	if err := privateDir(dir); err != nil {
		return 0, err
	}
	files, err := walFiles(dir, filepath.Base(head))
	if err != nil || len(files) < 3 {
		return 0, err
	}
	prefix, err := walPrefix(files, height)
	if err != nil {
		return 0, err
	}
	for i, name := range prefix {
		if err := os.Remove(name); err != nil {
			return i, err
		}
		// Even a crash between removals must leave contiguous indices.
		if err := cometnode.SyncDirectory(dir); err != nil {
			return i, err
		}
	}
	return len(prefix), nil
}

// CometBFT uses numeric indices padded to at least three digits. The
// active head follows the largest numbered segment, even after rollover.
func walFiles(dir, head string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var indices []int
	active := false
	for _, entry := range entries {
		st, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
			return nil, errWAL
		}
		name := entry.Name()
		if name == head {
			active = true
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(name, head+"."))
		if err != nil || n < 0 || name != fmt.Sprintf("%s.%03d", head, n) || st.Size() == 0 {
			return nil, errWAL
		}
		indices = append(indices, n)
	}
	if !active {
		return nil, errWAL
	}
	slices.Sort(indices)
	var names []string
	for i, n := range indices {
		if n-indices[0] != i {
			return nil, errWAL
		}
		names = append(names, filepath.Join(dir, fmt.Sprintf("%s.%03d", head, n)))
	}
	return append(names, filepath.Join(dir, head)), nil
}

// Scan before unlinking anything. WALEncoder writes each full record as one
// Group.Write, so a rotation cannot split a record across segments.
func walPrefix(files []string, height int64) (prefix []string, err error) {
	// Malformed protobuf payloads in old logs must never trigger removal.
	defer func() {
		if recover() != nil {
			prefix, err = nil, errWAL
		}
	}()
	last := int64(-1)
	keep := 0
	for i, name := range files {
		end, err := walEnd(name, last)
		if err != nil {
			return nil, err
		}
		if end == height && last < height {
			keep = i
		}
		last = end
	}
	if last != height || len(files) < 2 {
		return nil, errWAL
	}
	// Always leave at least the newest sealed file and the active head.
	return files[:min(keep, len(files)-2)], nil
}

func walEnd(name string, last int64) (int64, error) {
	r, err := os.Open(name)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	dec := consensus.NewWALDecoder(bufio.NewReader(r))
	for {
		record, err := dec.Decode()
		if err == io.EOF {
			return last, nil
		}
		if err != nil {
			return 0, err
		}
		if marker, ok := record.Msg.(consensus.EndHeightMessage); ok {
			if marker.Height <= last {
				return 0, errWAL
			}
			last = marker.Height
		}
	}
}
