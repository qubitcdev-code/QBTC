//go:build snapshot_scale

package main

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
)

// Use the public signed files from TestSnapshotVersionTransitions. Check
// every output directly against the pinned C bytes, without calling the
// wallet's owner sort, cursor encoder or coin decoder for expected results.
func TestSnapshotOwnerTransitions(t *testing.T) {
	dir := os.Getenv("QBTC_SNAPSHOT_BOUNDARY_DIR")
	if testing.Short() || dir == "" {
		t.Skip("requires the three signed boundary files")
	}
	manifest := walletManifest(t)
	nonce := sha256.Sum256([]byte("QNR2 ledger example"))
	copy(manifest[4:36], nonce[:])
	work := t.TempDir()
	file := filepath.Join(work, "manifest")
	must(t, os.WriteFile(file, manifest, 0600))
	open := func(src snapshotSource, init bool) (*wallet, error) {
		return openWallet(observer, file, fmt.Sprintf("%x", sha256.Sum256(manifest)), filepath.Join(work, "wallet"), init, src)
	}
	var prior request
	var large snapshotSource
	for i, tc := range []struct {
		name, pin  string
		coins, ids int
	}{
		{"first", "4d45df7cdd05b72e1d9217522fa88b2bf36c27df5c2b42ad773f61ab016de376", 245753, 16390},
		{"large", "3b3b24180d2df4890da261829d3fa8b5fa7724b077e0969f23e08760c2ace324", 245753, 16391},
		{"later", "7b5d2015cc1c70ad65c989c77e67b0cd64e9ae8f733ef109001b3ac3d4e06259", 245751, 16392},
	} {
		h := int64(131 + i)
		src := snapshotSource{path: filepath.Join(dir, tc.name+".snap"), pin: tc.pin}
		if i == 1 {
			large = src
		}
		started := time.Now()
		w, err := open(src, i == 0)
		must(t, err)
		elapsed := time.Since(started)
		if i > 0 {
			if _, err := w.execute(t.Context(), prior); !errors.Is(err, errRequest) {
				t.Fatal("previous file cursor survived the transition", err)
			}
		}
		raw, err := os.ReadFile(src.path)
		must(t, err)
		if fmt.Sprintf("%x", sha256.Sum256(raw)) != tc.pin {
			t.Fatal("changed signed fixture")
		}
		at := len(raw) - (tc.coins*94 + 421 + tc.ids*34)
		// Output numbers in this fixture are 0..15. Their four-byte
		// little-endian order agrees with numeric order in that range.
		byOwner := make(map[string][][]byte)
		totals := make(map[string]uint64)
		le := binary.LittleEndian
		for j := range tc.coins {
			coin := raw[at+j*94:][:94]
			if coin[0] != 'C' || le.Uint32(coin[33:]) > 15 || le.Uint64(coin[45:]) != 0 {
				t.Fatal("unexpected fixture coin")
			}
			owner := fmt.Sprintf("%x", coin[54:86])
			byOwner[owner] = append(byOwner[owner], coin)
			totals[owner] += le.Uint64(coin[37:])
		}
		started = time.Now()
		prior = request{}
		pages := 0
		for owner, coins := range byOwner {
			req := request{Method: "discover", Owner: owner, MinHeight: fmt.Sprint(h)}
			for offset := 0; offset < len(coins); offset += 16 {
				res, err := w.execute(t.Context(), req)
				must(t, err)
				page := res.(ownerPage)
				pages++
				if !page.Historical || page.Height != h || page.SnapshotSHA256 != tc.pin || page.Owner != owner ||
					page.Offset != offset || page.TotalOutputs != len(coins) || page.TotalAtoms != fmt.Sprint(totals[owner]) ||
					page.TotalQBTC != utxo.AmountFromUint64(totals[owner]).QBTCString() || len(page.Coins) != min(16, len(coins)-offset) ||
					(page.NextCursor != "") != (offset+16 < len(coins)) {
					t.Fatal("wrong page or totals", h, offset)
				}
				for j, got := range page.Coins {
					c := coins[offset+j]
					amount := utxo.AmountFromUint64(le.Uint64(c[37:]))
					if !got.Present || got.Owner != owner || got.Point != fmt.Sprintf("%x:%d", c[1:33], le.Uint32(c[33:])) ||
						got.First != fmt.Sprint(le.Uint64(c[86:])) || got.Atoms != amount.String() || got.QBTC != amount.QBTCString() {
						t.Fatal("wrong coin", h, offset+j)
					}
				}
				req.Cursor = page.NextCursor
				if offset == 0 && req.Cursor != "" {
					prior = req
				}
			}
		}
		if prior.Cursor == "" {
			t.Fatal("no pagination boundary")
		}
		must(t, w.Close())
		t.Logf("height=%d outputs=%d pages=%d load=%s page_checks=%s", h, tc.coins, pages, elapsed, time.Since(started))
	}
	// The lower height has a higher format version. A valid old pin
	// cannot override the retained signed height.
	if w, err := open(large, false); !errors.Is(err, errStale) {
		if w != nil {
			w.Close()
		}
		t.Fatal("expected historical rollback rejection", err)
	}
}
