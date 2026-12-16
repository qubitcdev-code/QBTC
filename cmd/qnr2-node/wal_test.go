package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cometbft/cometbft/consensus"
	"github.com/cometbft/cometbft/types"
)

func walBytes(t *testing.T, heights ...int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := consensus.NewWALEncoder(&buf)
	for _, height := range heights {
		msg := consensus.TimedWALMessage{Time: time.Unix(1700000000, 0), Msg: consensus.EndHeightMessage{Height: height}}
		if err := enc.Encode(&msg); err != nil {
			t.Fatal(err)
		}
	}
	// A tail after the latest marker must be preserved byte for byte.
	if err := enc.Encode(&consensus.TimedWALMessage{Time: time.Unix(1700000001, 0), Msg: types.EventDataRoundState{Height: 42, Round: 2, Step: "RoundStepPrevote"}}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testWAL(t *testing.T, entries map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, raw := range entries {
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "wal")
}

func checkWAL(t *testing.T, head string, entries map[string][]byte) {
	t.Helper()
	dir := filepath.Dir(head)
	present, err := os.ReadDir(dir)
	if err != nil || len(present) != len(entries) {
		t.Fatalf("wrong files: %v %v", present, err)
	}
	for name, raw := range entries {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("WAL file changed: %s %v", name, err)
		}
	}
}

func TestCompactWALRecovery(t *testing.T) {
	for _, active := range []bool{true, false} {
		for _, interrupted := range []bool{true, false} {
			t.Run(fmt.Sprintf("tipInHead=%v/partial=%v", active, interrupted), func(t *testing.T) {
				data := map[string][]byte{"wal.997": walBytes(t, 29), "wal.998": walBytes(t, 30), "wal.999": walBytes(t, 39, 41), "wal.1000": walBytes(t), "wal": walBytes(t)}
				if active {
					data["wal"] = walBytes(t, 42)
				}
				if interrupted {
					delete(data, "wal.997")
				}
				head := testWAL(t, data)
				tip := int64(41)
				delete(data, "wal.997")
				delete(data, "wal.998")
				if active {
					tip++
					delete(data, "wal.999")
				}
				for range 2 {
					if err := trimWAL(head, tip); err != nil {
						t.Fatal(err)
					}
					checkWAL(t, head, data)
				}
			})
		}
	}
}

func TestCompactWALSkipsUncertainHistory(t *testing.T) {
	valid := walBytes(t, 3)
	damaged := bytes.Clone(valid)
	damaged[8] ^= 1
	for _, which := range []string{"gap", "damaged", "missing", "ahead", "duplicate", "malformed", "partial", "older", "orphan", "permissions", "symlink", "genesis"} {
		t.Run(which, func(t *testing.T) {
			data := map[string][]byte{"wal.003": walBytes(t, 1), "wal.004": walBytes(t, 2), "wal.005": valid, "wal": walBytes(t, 4)}
			height := int64(4)
			switch which {
			case "gap":
				delete(data, "wal.004")
			case "damaged":
				data["wal.005"] = damaged
			case "missing":
				height = 5
			case "ahead":
				height = 3
			case "duplicate":
				data["wal"] = walBytes(t, 4, 4)
			case "malformed":
				data["wal.0006"] = valid
			case "partial":
				data["wal"] = append(data["wal"], 1)
			case "older":
				data["wal.003"] = damaged
			case "orphan":
				delete(data, "wal")
			case "genesis":
				height = 0
			}
			head := testWAL(t, data)
			if which == "permissions" {
				if err := os.Chmod(head+".004", 0644); err != nil {
					t.Fatal(err)
				}
			}
			if which == "symlink" {
				if err := os.Symlink(head, head+".006"); err != nil {
					t.Fatal(err)
				}
				data["wal.006"] = data["wal"]
			}
			if err := trimWAL(head, height); (err == nil) != (height == 0) {
				t.Fatal(err)
			}
			checkWAL(t, head, data)
		})
	}
}
