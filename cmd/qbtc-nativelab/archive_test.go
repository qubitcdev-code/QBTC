package main

import (
	"errors"
	"github.com/qubitcdev-code/QBTC/internal/nativelab"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestArchivePublication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "proof")
	interrupted := errors.New("interrupted")
	if _, err := publishArchive(path, func(w io.Writer) (*nativelab.Report, error) {
		_, _ = io.WriteString(w, "partial")
		return nil, interrupted
	}); !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("partial publication", entries, err)
	}
	save := func(s string) error {
		_, err := publishArchive(path, func(w io.Writer) (*nativelab.Report, error) {
			_, err := io.WriteString(w, s)
			return &nativelab.Report{}, err
		})
		return err
	}
	requireOK(t, save("first"))
	if err := save("second"); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	requireOK(t, err)
	info, err := os.Stat(path)
	requireOK(t, err)
	if string(data) != "first" || info.Mode().Perm()&0077 != 0 {
		t.Fatal("archive changed or exposed")
	}
}

func TestOfflineFlagScope(t *testing.T) {
	for _, args := range [][]string{
		{"verify", "--experimental", "--genesis", "g", "--height", "2"},
		{"verify", "--experimental", "--rpc", "http://127.0.0.1:1234"},
		{"verify", "--experimental", "--docker-subnet", "172.21.23.0/24"},
		{"spend", "--experimental", "--archive", "out"},
		{"verify", "--archive", "proof", "--height", "1", "--genesis", "g"},
	} {
		if err := run(t.Context(), args); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed to reject flags %v: %v", args, err)
		}
	}
}
