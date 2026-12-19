package qtree

import (
	"bytes"
	"encoding/binary"
	"errors"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestSnapshotRoot(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "tree"))
	var records int
	for _, limit := range []int{0, 1, 2, 9, 4095, 4096, 4097} {
		changes := make(map[string][]byte)
		for i := records; i < limit; i++ {
			key := binary.BigEndian.AppendUint32(nil, uint32(i))
			changes[string(key)] = []byte{byte(i)}
		}
		records = limit
		want := apply(t, db, changes, true)
		got, err := SnapshotRoot(records, func(visit func([]byte, []byte) error) error {
			// A streaming source can reuse both buffers between visits.
			k, v := make([]byte, 4), make([]byte, 1)
			for i := range records {
				binary.BigEndian.PutUint32(k, uint32(i))
				v[0] = byte(i)
				if err := visit(k, v); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil || got != want {
			t.Fatalf("record count %d, got %x, want %x, error %v", records, got, want, err)
		}
	}
}

func TestSnapshotRootRejectsIncompleteInput(t *testing.T) {
	failure := errors.New("source failure")
	for _, tc := range []struct {
		name  string
		count int
		keys  []string
		value []byte
		err   error
	}{
		{"negative", -1, nil, nil, nil},
		{"oversize", 1<<20 + 1, nil, nil, nil},
		{"empty key", 1, []string{""}, []byte{1}, nil},
		{"long key", 1, []string{string(bytes.Repeat([]byte{'k'}, bolt.MaxKeySize+1))}, []byte{1}, nil},
		{"nil value", 1, []string{"a"}, nil, nil},
		{"duplicate", 2, []string{"a", "a", "b"}, []byte{1}, nil},
		{"unordered", 2, []string{"b", "a"}, []byte{1}, nil},
		{"missing", 2, []string{"a"}, []byte{1}, nil},
		{"extra", 1, []string{"a", "b"}, []byte{1}, nil},
		{"error", 1, []string{"a"}, []byte{1}, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scan := func(visit func([]byte, []byte) error) error {
				if tc.count < 0 || tc.count > 1<<20 {
					t.Fatal("visited a source outside the memory bound")
				}
				for _, key := range tc.keys {
					// A source ignoring a visit error cannot publish a root.
					_ = visit([]byte(key), tc.value)
				}
				return tc.err
			}
			root, err := SnapshotRoot(tc.count, scan)
			if err == nil || root != (digest{}) || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Fatal("expected no root and a scan failure", root, err)
			}
			db := open(t, filepath.Join(t.TempDir(), "tree"))
			if err := RebuildSnapshot(db, tc.count, scan, empty); err == nil || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Fatal("expected a failed import", err)
			}
			requireIncomplete(t, db)
		})
	}
}
