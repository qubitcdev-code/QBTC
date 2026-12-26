//go:build devnet_integration

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func checkReplicaProfile(t *testing.T, path string, manifest []byte, pin [32]byte, want storageProfile) {
	t.Helper()
	s, err := qledger.OpenReplica(path, manifest, pin)
	if err != nil {
		t.Fatal(err)
	}
	got := storageProfile{s.ResidentIndex(), s.PackedJournal(), s.HeightJournal()}
	if err := s.Close(); err != nil || got != want {
		t.Fatalf("storage %s: got %+v, want %+v, close=%v", path, got, want, err)
	}
}

// The stopped observer and compact validator may have different tips.
// Compare the same signed execution across nodes and the exact local tip
// against the validator's original full application journal.
func recoverCompact(t *testing.T, bin, wallet, root string, manifest []byte, next *types.SignedHeader, profile storageProfile) string {
	t.Helper()
	h := next.Height - 1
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
	checkReplicaProfile(t, db, manifest, [32]byte{}, profile)
	checkReplicaProfile(t, filepath.Join(archive, "data", "qnr2.db"), manifest, [32]byte{}, profile)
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
	checkOfflineInspection(t, bin, wallet, source, manifest, file, next)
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
	checkReplicaProfile(t, filepath.Join(compact, "data", "qnr2-"+pin+".db"), manifest, sha256.Sum256(read(file)), storageProfile{})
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
	checkWindow := func(home string, version int, exports []snapshotReport, extra ...string) {
		t.Helper()
		args := []string{"snapshot-window", "--experimental", "--home", home,
			"--manifest-pin", fmt.Sprintf("%x", sha256.Sum256(manifest)), "--height", strconv.FormatInt(h, 10)}
		cmd := exec.CommandContext(t.Context(), bin, append(args, extra...)...)
		cmd.Stderr = os.Stderr
		raw, err := cmd.Output()
		var w qledger.SnapshotWindow
		if err != nil || json.Unmarshal(raw, &w) != nil || w.Tip != exports[0].Tip ||
			len(w.Rows) != int(w.Tip-h) || w.Latest == nil || *w.Latest != w.Tip-1 {
			t.Fatalf("window: %v, %s", err, raw)
		}
		for _, exported := range exports {
			row := w.Rows[exported.Height-h]
			if row.Height != exported.Height || row.RequiredBytes != exported.Bytes ||
				row.AppHash != exported.Root || row.ResultsHash != exported.Results || row.Version != version {
				t.Fatal("window differs from export", row, exported)
			}
			if version == 3 && (w.MaxIDs != 2097152 || row.FitsIDs == nil || !*row.FitsIDs) ||
				version == 1 && (w.MaxIDs != 0 || row.FitsIDs != nil) {
				t.Fatal("unexpected ID budget", w.MaxIDs, row.FitsIDs)
			}
		}
	}
	checkWindow(archive, 1, []snapshotReport{source})
	checkWindow(compact, 1, []snapshotReport{local, reference})
	checkWindow(compact, 1, []snapshotReport{candidate, newer}, "--source-pin", pin)
	pagedFile := file + ".paged"
	paged := call(true, "snapshot", archive, pagedFile, h, "--paged")
	checkWindow(archive, 3, []snapshotReport{paged}, "--paged")
	restored := call(true, "restore", compact, pagedFile, h, "--snapshot-pin", paged.SHA)
	checkReplicaProfile(t, filepath.Join(compact, "data", "qnr2-"+paged.SHA+".db"), manifest, sha256.Sum256(read(pagedFile)), storageProfile{})
	repeated := call(true, "snapshot", compact, pagedFile+".again", h, "--paged", "--source-pin", paged.SHA)
	back := call(true, "snapshot", compact, pagedFile+".legacy", h+1, "--source-pin", paged.SHA)
	if paged.SHA == pin || repeated.SHA != paged.SHA || !equalTip(candidate, restored) || back.SHA != reference.SHA {
		t.Fatal("paged recovery changed the execution or default format")
	}
	checkWindow(compact, 3, []snapshotReport{restored, repeated}, "--source-pin", paged.SHA, "--paged")
	if !equalTip(newer, reference) || newer.SHA != reference.SHA {
		t.Fatal("re-export disagrees with journal")
	}
	if !bytes.Equal(original, read(db)) || !bytes.Equal(signer, read(pos)) {
		t.Fatal("offline commands modified original journal or signer")
	}
	return pin
}

func checkOfflineInspection(t *testing.T, bin, wallet string, source snapshotReport, manifest []byte, file string, next *types.SignedHeader) {
	t.Helper()
	dir := t.TempDir()
	name := filepath.Join(dir, "manifest.bin")
	if err := os.WriteFile(name, manifest, 0400); err != nil {
		t.Fatal(err)
	}
	manifestPin := fmt.Sprintf("%x", sha256.Sum256(manifest))
	inspect := func() ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), bin, "inspect-snapshot", "--experimental",
			"--manifest", name, "--manifest-pin", manifestPin, "--file", file, "--snapshot-pin", source.SHA)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TMPDIR="+dir)
		return cmd.Output()
	}
	raw, err := inspect()
	var r qledger.SnapshotInspection
	if err != nil || json.Unmarshal(raw, &r) != nil || bytes.Count(raw, []byte("\n")) != 1 {
		t.Fatalf("inspection failed: %v %s", err, raw)
	}
	if r.Chain != source.Chain || r.Height != source.Height || r.SuccessorHeight != source.Height+1 ||
		r.ManifestSHA != manifestPin || r.SHA != source.SHA || r.Root != source.Root || r.Results != source.Results ||
		r.Version != 1 || int64(r.Bytes) != source.Bytes || r.RemainingBytes != 32<<20-r.Bytes ||
		r.LiveCoins != 1 || r.IDs != 1 || r.Records != 3 || r.RemainingCoins != 262142 ||
		r.Live.String() != "100000000000000000000" || !r.Burned.IsZero() ||
		r.Root != fmt.Sprintf("%x", []byte(next.AppHash)) || r.Results != fmt.Sprintf("%x", []byte(next.LastResultsHash)) ||
		r.Chain != next.ChainID || r.SuccessorHeight != next.Height {
		t.Fatalf("inspection differs from the signed export: %+v", r)
	}
	source.SHA = manifestPin
	var exit *exec.ExitError
	if raw, err = inspect(); !errors.As(err, &exit) || exit.ExitCode() != 1 || len(raw) != 0 ||
		!bytes.Contains(exit.Stderr, []byte("invalid or untrusted QNR2 application snapshot")) {
		t.Fatalf("wrong rejection for untrusted snapshot: %v %s", err, raw)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 || files[0].Name() != "manifest.bin" {
		t.Fatal("unexpected persistent inspection state", err)
	}

	genesis, err := qledger.New(manifest)
	if err != nil {
		t.Fatal(err)
	}
	owner := fmt.Sprintf("%x", genesis.Validators()[0].Owner)
	cmd := exec.CommandContext(t.Context(), wallet, "--experimental", "--rpc", "127.0.0.1:1",
		"--manifest", name, "--pin", manifestPin, "--snapshot", file, "--snapshot-pin", r.SHA,
		"--state", filepath.Join(t.TempDir(), "wallet"), "--init")
	cmd.Dir = dir
	cmd.Stdin = bytes.NewBufferString(fmt.Sprintf(`{"method":"discover","owner":"%s","min_height":"%d"}`, owner, r.Height))
	var page struct {
		Chain      string `json:"chain"`
		Owner      string `json:"owner"`
		Historical bool   `json:"historical"`
		SHA        string `json:"snapshot_sha256"`
		Height     int64  `json:"height,string"`
		AppHash    string `json:"app_hash"`
		Results    string `json:"results_hash"`
		Successor  string `json:"successor"`
		Total      string `json:"total_atoms"`
		Outputs    int    `json:"total_outputs"`
	}
	raw, err = cmd.Output()
	if err != nil || json.Unmarshal(raw, &page) != nil || !page.Historical ||
		page.Height != r.Height || page.Chain != r.Chain || page.SHA != r.SHA || page.Owner != owner ||
		page.Successor != fmt.Sprintf("%x", []byte(next.Commit.BlockID.Hash)) || page.AppHash != r.Root || page.Results != r.Results ||
		page.Total != r.Live.String() || page.Outputs != r.LiveCoins {
		t.Fatalf("wallet disagrees with inspection: %v %s", err, raw)
	}
}
