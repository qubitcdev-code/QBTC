package qledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
)

func inspectFixture(t *testing.T, manifest []byte, file string, pin utxo.Hash) *SnapshotInspection {
	t.Helper()
	source := filepath.Join(t.TempDir(), "manifest.bin")
	appMust(t, os.WriteFile(source, manifest, 0400))
	r, err := InspectSnapshot(source, file, sha256.Sum256(manifest), pin)
	appMust(t, err)
	if r == nil {
		t.Fatal("missing snapshot inspection")
	}
	raw, err := os.ReadFile(source)
	appMust(t, err)
	if !bytes.Equal(raw, manifest) {
		t.Fatal("modified manifest")
	}
	return r
}

func TestInspectSnapshot(t *testing.T) {
	f, file, pin := snapshotFixture(t)
	manifest := ledgerManifest(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	appMust(t, os.Chmod(file, 0400))
	info, err := os.Stat(file)
	appMust(t, err)
	r := inspectFixture(t, manifest, file, pin)
	if r.Version != 1 || r.Bytes != int(info.Size()) || r.MaxBytes != 32<<20 || r.RemainingBytes != 32<<20-r.Bytes ||
		r.LiveCoins != 2 || r.IDs != 5 || r.Records != 8 || r.MaxCoins != 262143 || r.RemainingCoins != 262141 {
		t.Fatalf("wrong portable capacity %+v", r)
	}
	if r.Chain != f.app.doc.ChainID || r.Height != 2 || r.SuccessorHeight != 3 ||
		r.Root != fmt.Sprintf("%x", []byte(f.successor.AppHash)) || r.Results != fmt.Sprintf("%x", []byte(f.successor.LastResultsHash)) ||
		r.ManifestSHA != fmt.Sprintf("%x", sha256.Sum256(manifest)) || r.SHA != fmt.Sprintf("%x", pin) {
		t.Fatal("wrong snapshot identity")
	}
	s, _ := f.app.Store().Tip()
	totals, counters := s.Totals(), s.Counters()
	left, err := counters.Outstanding(totals)
	appMust(t, err)
	if r.Issued != totals.Issued || r.Gross != totals.Gross || r.Burned != totals.Burned || r.Rewards != totals.Rewards ||
		r.Fees != counters.Fees || r.Redeemed != ([4]utxo.Amount{}) || r.Unclaimed != left || r.Live != utxo.AmountFromUint64(85) {
		t.Fatal("wrong monetary totals")
	}
	raw, err := json.Marshal(r)
	appMust(t, err)
	var report struct {
		Live     string    `json:"live_atoms"`
		Redeemed [4]string `json:"redeemed_atoms"`
		Issued   [6]string `json:"issued_atoms"`
	}
	appMust(t, json.Unmarshal(raw, &report))
	if report.Live != "85" || report.Redeemed != [4]string{"0", "0", "0", "0"} || report.Issued[5] != "0" {
		t.Fatal("lost exact integer amounts")
	}
	if n, err := os.ReadDir(tmp); err != nil || len(n) > 0 {
		t.Fatalf("temporary state survived: %v, %v", n, err)
	}
	original, err := os.ReadFile(file)
	appMust(t, err)
	if sha256.Sum256(original) != pin {
		t.Fatal("modified snapshot")
	}
}

func TestInspectSnapshotRejectsUntrustedInputs(t *testing.T) {
	_, file, pin := snapshotFixture(t)
	manifest := ledgerManifest(t)
	named := filepath.Join(t.TempDir(), "manifest")
	appMust(t, os.WriteFile(named, manifest, 0600))
	digest := sha256.Sum256(manifest)
	work := t.TempDir()
	t.Setenv("TMPDIR", work)
	reject := func(m, x string, ground, portable utxo.Hash) {
		t.Helper()
		if r, err := InspectSnapshot(m, x, ground, portable); err == nil || r != nil {
			t.Fatal("unexpected inspection result", r, err)
		}
		if n, err := os.ReadDir(work); err != nil || len(n) > 0 {
			t.Fatal("temporary state survived a failed audit", n, err)
		}
	}
	reject(named, file, pin, digest)
	reject(named, file, utxo.Hash{}, pin)
	reject(named, file, digest, utxo.Hash{})
	reject(named, file, pin, pin)
	reject(named, file, digest, digest)
	reject(named+".missing", file, digest, pin)
	reject(named, file+".missing", digest, pin)
	for i, input := range []string{file, named} {
		link := input + ".link"
		appMust(t, os.Symlink(input, link))
		large := input + ".oversized"
		appMust(t, os.WriteFile(large, nil, 0600))
		appMust(t, os.Truncate(large, []int64{(32 << 20) + 1, headerSize + grantSize*maxGrants + 1}[i]))
		for _, invalid := range []string{link, large, filepath.Dir(input)} {
			if i == 0 {
				reject(named, invalid, digest, pin)
			} else {
				reject(invalid, file, digest, pin)
			}
		}
	}
	original, err := os.ReadFile(file)
	appMust(t, err)
	bad := file + ".changed"
	testBytes := func(raw []byte) {
		t.Helper()
		appMust(t, os.WriteFile(bad, raw, 0600))
		reject(named, bad, digest, sha256.Sum256(raw))
		unchanged, err := os.ReadFile(bad)
		appMust(t, err)
		if !bytes.Equal(unchanged, raw) {
			t.Fatal("modified rejected input")
		}
	}
	testBytes(nil)
	testBytes(original[:len(original)-1])
	testBytes(append(bytes.Clone(original), 0))
	raw := bytes.Clone(original)
	raw[len("QNR2/SNAPSHOT/")] = '2'
	testBytes(raw)
	// Keep the outer digest valid while changing the signed certificate.
	cert := len(snapshotMagic) + 32 + 8
	raw = bytes.Clone(original)
	raw[cert+4+int(le.Uint32(raw[cert:]))-1] ^= 1
	testBytes(raw)
	// A coin remains well formed after an owner change, but its tree
	// can no longer match the signed root. Require the full audit.
	raw = bytes.Clone(original)
	row := cert + 4 + int(le.Uint32(raw[cert:])) + 32
	first := row + 4 + int(le.Uint32(raw[row:])) + 64 + 4
	if raw[first] != 'C' {
		t.Fatal("expected a coin")
	}
	// Only a non-genesis coin can change owner without failing the grant check.
	g, err := New(manifest)
	appMust(t, err)
	changed := false
	for pos := first; raw[pos] == 'C'; pos += 94 {
		if g.changes[string(raw[pos:pos+37])] == nil {
			raw[pos+37+17] ^= 1
			changed = true
			break
		}
	}
	if !changed {
		t.Fatal("no regular output")
	}
	if _, err := decodeSnapshot(raw, manifest, sha256.Sum256(raw), *g, false); err != nil {
		t.Fatalf("test must reach the full tree audit: %v", err)
	}
	testBytes(raw)
	altered := bytes.Clone(manifest)
	altered[4] ^= 1
	appMust(t, os.WriteFile(named, altered, 0600))
	reject(named, file, sha256.Sum256(altered), pin)
	appMust(t, os.WriteFile(named, manifest, 0600))
	t.Setenv("TMPDIR", filepath.Join(work, "missing"))
	reject(named, file, digest, pin)
}
