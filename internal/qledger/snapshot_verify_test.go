package qledger

import (
	"bytes"
	"crypto/sha256"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

func TestReadOnlySnapshotWithoutScratch(t *testing.T) {
	_, file, pin := snapshotFixture(t)
	dir := t.TempDir()
	manifest := ledgerManifest(t)
	source := filepath.Join(dir, "manifest.bin")
	appMust(t, os.WriteFile(source, manifest, 0400))
	p := sha256.Sum256(manifest)
	expected, err := InspectSnapshot(source, file, p, pin)
	appMust(t, err)
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
	got, err := InspectSnapshot(source, file, p, pin)
	appMust(t, err)
	if *got != *expected {
		t.Fatal("different inspection without scratch storage")
	}
	s, err := ReadSnapshot(file, manifest, pin)
	appMust(t, err)
	if len(s.Coins) != got.LiveCoins || s.Successor.Height != got.SuccessorHeight {
		t.Fatal("wallet and inspection disagree")
	}
	if live, view, err := FollowSnapshot(file, manifest, pin); err == nil || live != nil || view != nil {
		t.Fatal("live follower requires mutable state")
	}
	// The application restore creates its database at the requested path.
	raw, _ := appProfile(t)
	appMust(t, RestoreSnapshot(filepath.Join(dir, "restore.db"), raw, file, pin))
}

// Recompute an incremental root for each set, including invalid states.
// A root mismatch must not mask the independent semantic checks. These
// fixtures test the layer after certificate and format verification.
func TestReadOnlySnapshotStateAudit(t *testing.T) {
	_, file, pin := snapshotFixture(t)
	base, g, _, err := loadSnapshotFile(file, ledgerManifest(t), pin, false)
	appMust(t, err)
	original := make(map[string][]byte)
	var spent, ordinary, coin string
	appMust(t, walkSnapshot(base.leaves, func(k, v []byte) error {
		original[string(k)] = v
		if k[0] == 'C' && g.changes[string(k)] == nil {
			coin, ordinary = string(k), string(idKey(utxo.Hash(k[1:33])))
		}
		return nil
	}))
	for k := range g.changes {
		if k[0] == 'C' && original[k] == nil {
			spent = "I" + k[1:33]
			break
		}
	}
	if spent == "" || ordinary == "" || spent == ordinary || original[spent] == nil || original[ordinary] == nil {
		t.Fatal("fixture must retain a spent grant ID and reference a live transfer ID")
	}
	for _, name := range []string{"valid", "spent grant", "missing reference", "wrong sum", "wrong header", "bad marker"} {
		t.Run(name, func(t *testing.T) {
			records := maps.Clone(original)
			switch name {
			case "spent grant":
				delete(records, spent)
			case "missing reference":
				delete(records, ordinary)
			case "wrong sum":
				c, err := decodeCoin(records[coin])
				appMust(t, err)
				c.Value, err = c.Value.Add(utxo.AmountFromUint64(1))
				appMust(t, err)
				records[coin] = c.encode()
			case "wrong header":
				records["H"] = bytes.Clone(records["H"])
				records["H"][0] ^= 1
			case "bad marker":
				records[ordinary] = []byte{0}
			}
			s := *base
			s.leaves = le.AppendUint32(nil, uint32(len(records)))
			for _, k := range slices.Sorted(maps.Keys(records)) {
				s.leaves = append(s.leaves, k...)
				s.leaves = append(s.leaves, records[k]...)
			}
			db, err := bolt.Open(filepath.Join(t.TempDir(), "tree"), 0600, nil)
			appMust(t, err)
			defer db.Close()
			appMust(t, db.View(func(tx *bolt.Tx) error {
				var e error
				s.base.root, e = qtree.Preview(tx, records)
				return e
			}))
			root, err := qtree.SnapshotRoot(len(records), func(visit func([]byte, []byte) error) error {
				return walkSnapshot(s.leaves, visit)
			})
			appMust(t, err)
			if root != s.base.root {
				t.Fatal("fixture roots disagree")
			}
			got := s.verifyTree(g)
			_, disk := s.rebuild(db, g)
			if (got == nil) != (name == "valid") || (disk == nil) != (name == "valid") {
				t.Fatalf("read-only audit %v, disk audit %v", got, disk)
			}
		})
	}
}

func TestReadOnlySnapshotGenesisLink(t *testing.T) {
	f := makeWallet(t)
	dir := t.TempDir()
	file, source := filepath.Join(dir, "one"), filepath.Join(dir, "manifest")
	pin, err := f.app.ExportSnapshot(file, f.signed(t, f.current, types.BlockIDFlagAbsent))
	appMust(t, err)
	manifest := ledgerManifest(t)
	appMust(t, os.WriteFile(source, manifest, 0400))
	s, g, raw, err := loadSnapshotFile(file, manifest, pin, false)
	appMust(t, err)
	appMust(t, s.verifyTree(g))
	if s.base.state.height != 1 {
		t.Fatal("expected the first non-genesis height")
	}
	// Alter the unsigned parent and maintain the exact local journal
	// relationships. The signed successor still authenticates this root.
	parent := len(snapshotMagic) + 32 + 8 + 4 + len(s.certificate)
	raw[parent] ^= 1
	row, _ := record(utxo.Hash(raw[parent:parent+32]), s.base.root, 1, s.base.row[64:])
	start := parent + 32 + 4
	copy(raw[start:], row)
	copy(raw[start+len(row):], fingerprint(utxo.Hash(s.decision[:32]), row))
	bad := sha256.Sum256(raw)
	appMust(t, os.WriteFile(file, raw, 0600))
	parsed, err := decodeSnapshot(raw, manifest, bad, g, false)
	appMust(t, err)
	if parsed.verifyTree(g) == nil {
		t.Fatal("accepted a different genesis chain digest")
	}
	if got, err := ReadSnapshot(file, manifest, bad); err == nil || got != nil {
		t.Fatal("returned an invalid wallet view")
	}
	if got, err := InspectSnapshot(source, file, sha256.Sum256(manifest), bad); err == nil || got != nil {
		t.Fatal("returned a partial inspection")
	}
	profile, _ := appProfile(t)
	if err := RestoreSnapshot(filepath.Join(dir, "new.db"), profile, file, bad); err == nil {
		t.Fatal("restore accepted a different genesis chain digest")
	}
}
