//go:build devnet_integration

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

// The stopped observer and compact validator may have different tips.
// Compare the same signed execution across nodes and the exact local tip
// against the validator's original full application journal.
func recoverCompact(t *testing.T, bin, root string, manifest []byte, h int64, resident bool) string {
	t.Helper()
	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "state")
	compact, archive := filepath.Join(root, "node3"), filepath.Join(root, "node4")
	db, pos := filepath.Join(compact, "data", "qnr2.db"), filepath.Join(compact, "validator", "state.json")
	original, signer := read(db), read(pos)
	checkProfile := func(path string, pin [32]byte, want bool) {
		t.Helper()
		s, err := qledger.OpenReplica(path, manifest, pin)
		if err != nil {
			t.Fatal(err)
		}
		got := s.ResidentIndex()
		if err := s.Close(); err != nil || got != want {
			t.Fatalf("resident index: got %v, want %v, close: %v", got, want, err)
		}
	}
	checkProfile(db, [32]byte{}, resident)
	checkProfile(filepath.Join(archive, "data", "qnr2.db"), [32]byte{}, resident)
	call := func(valid bool, mode, home, name string, height int64, extra ...string) snapshotReport {
		t.Helper()
		args := []string{mode, "--experimental", "--home", home, "--manifest-pin", fmt.Sprintf("%x", sha256.Sum256(manifest)), "--file", name, "--height", strconv.FormatInt(height, 10)}
		cmd := exec.CommandContext(t.Context(), bin, append(args, extra...)...)
		cmd.Stderr = os.Stderr
		raw, err := cmd.Output()
		var r snapshotReport
		if !valid {
			if err == nil || len(raw) != 0 {
				t.Fatalf("unexpected %s success", mode)
			}
			return r
		}
		if err != nil || json.Unmarshal(raw, &r) != nil || r.Height != height || r.Tip <= height || r.SHA != fmt.Sprintf("%x", sha256.Sum256(read(name))) {
			t.Fatalf("%s: invalid report %s, %v", mode, raw, err)
		}
		return r
	}
	source := call(true, "snapshot", archive, file, h)
	local := call(true, "snapshot", compact, file+".local", h)
	call(false, "snapshot", archive, file, h)
	call(false, "snapshot", compact, file+".pending", local.Tip)
	pin := source.SHA
	call(false, "restore", archive, file, h, "--snapshot-pin", pin)
	call(false, "restore", compact, file, h+1, "--snapshot-pin", pin)
	damaged := file + ".truncated"
	if err := os.WriteFile(damaged, read(file)[:16], 0600); err != nil {
		t.Fatal(err)
	}
	call(false, "restore", compact, damaged, h, "--snapshot-pin", pin)
	candidate := call(true, "restore", compact, file, h, "--snapshot-pin", pin)
	checkProfile(filepath.Join(compact, "data", "qnr2-"+pin+".db"), sha256.Sum256(read(file)), false)
	call(false, "restore", compact, file, h, "--snapshot-pin", pin)
	if source.Root != candidate.Root || source.Results != candidate.Results || source.Chain != candidate.Chain {
		t.Fatal("cross-node snapshot mismatch")
	}
	equalTip := func(a, b snapshotReport) bool {
		for _, r := range []*snapshotReport{&a, &b} {
			r.OpenMicros, r.DatabaseBytes, r.Bytes = 0, 0, 0
			r.SHA = ""
		}
		return a == b
	}
	if !equalTip(candidate, local) {
		t.Fatalf("restored state mismatch %+v vs %+v", candidate, local)
	}
	newer := call(true, "snapshot", compact, file+".newer", h+1, "--source-pin", pin)
	reference := call(true, "snapshot", compact, file+".reference", h+1)
	if !equalTip(newer, reference) || newer.SHA != reference.SHA {
		t.Fatal("re-export disagrees with journal")
	}
	if !bytes.Equal(original, read(db)) || !bytes.Equal(signer, read(pos)) {
		t.Fatal("offline commands modified original journal or signer")
	}
	return pin
}
