//go:build snapshot_scale

package main

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

// Read only the framing and the three C records for independent expectations.
// The wallet authenticates the entire file, including the permanent ID pages.
func pagedOwnerCoins(t *testing.T, path string, ids int) map[string][]coinResult {
	t.Helper()
	f, err := os.Open(path)
	must(t, err)
	defer f.Close()
	var header [24]byte
	_, err = f.ReadAt(header[:], 0)
	must(t, err)
	info, err := f.Stat()
	must(t, err)
	le := binary.LittleEndian
	base := int64(le.Uint32(header[16:]))
	if string(header[:16]) != "QNR2/SNAPSHOT/3\x00" || int(le.Uint32(header[20:])) != ids ||
		info.Size() != base+32*int64(ids) {
		t.Fatal("unexpected paged fixture", path)
	}
	coins := make(map[string][]coinResult)
	for i := range 3 {
		c := make([]byte, 94)
		_, err = f.ReadAt(c, base-421-int64(3-i)*94)
		must(t, err)
		if c[0] != 'C' || le.Uint32(c[33:]) != 0 || le.Uint64(c[45:]) != 0 {
			t.Fatal("unexpected fixture output", i)
		}
		owner := fmt.Sprintf("%x", c[54:86])
		value := utxo.AmountFromUint64(le.Uint64(c[37:]))
		coins[owner] = append(coins[owner], coinResult{Point: fmt.Sprintf("%x:0", c[1:33]), Present: true,
			Owner: owner, Atoms: value.String(), QBTC: value.QBTCString(), First: fmt.Sprint(le.Uint64(c[86:]))})
	}
	return coins
}

// Reuse the public files from TestPagedSnapshotBeyondLegacyLimits.
func TestPagedSnapshotOwners(t *testing.T) {
	dir := os.Getenv("QBTC_PAGED_FIXTURE_DIR")
	if dir == "" {
		t.Skip("requires signed paged fixtures")
	}
	ids, height := 1_049_000, int64(8202)
	pins := [2]string{
		"6beb6490a4d8904a91bd86cabae54a0458e022cf7a4b4834fd58cf18a2f4b2d1",
		"ea71e1eef2509f4c4f7133fc5281033c5d9314ab22121ca4fd050e240525fd3c",
	}
	if testing.Short() {
		ids, height = 518, 10
		pins = [2]string{
			"0575411b0720efdfff8828e4dedd5c5d0916f8a7cc79cba52f3074ea672f4f72",
			"c0afab3c7948237ab1495ec3fbd9753098fc4b5553f4b681308c89fdd081be34",
		}
	}
	manifest := walletManifest(t)
	nonce := sha256.Sum256([]byte("QNR2 ledger example"))
	copy(manifest[4:36], nonce[:])
	genesis, err := qledger.New(manifest)
	must(t, err)
	state := filepath.Join(t.TempDir(), "wallet")
	// Two million claimed atoms less both claim fees, one merge fee
	// and one atom per self-transfer. The final payment costs one more.
	change := uint64(2_000_000 - 3 - (ids - 8))
	payment := change - 1
	totals := [2][4]uint64{{84 + change, 1}, {84, 1 + payment}}
	for i, name := range []string{"first.snap", "later.snap"} {
		src := snapshotSource{path: filepath.Join(dir, name), pin: pins[i]}
		want := pagedOwnerCoins(t, src.path, ids+i)
		started := time.Now()
		w, err := openWallet(observer, filepath.Join(dir, "manifest.bin"), fmt.Sprintf("%x", sha256.Sum256(manifest)), state, i == 0, src)
		must(t, err)
		h := height + int64(i)
		for j, v := range genesis.Validators() {
			owner := fmt.Sprintf("%x", v.Owner)
			reply, err := w.execute(t.Context(), request{Method: "discover", Owner: owner, MinHeight: fmt.Sprint(h)})
			must(t, err)
			page := reply.(ownerPage)
			amount := utxo.AmountFromUint64(totals[i][j])
			if !page.Historical || page.Height != h || page.SnapshotSHA256 != src.pin || page.Owner != owner ||
				page.TotalAtoms != amount.String() || page.TotalQBTC != amount.QBTCString() || page.Offset != 0 ||
				page.TotalOutputs != len(want[owner]) || page.NextCursor != "" || page.Coins == nil || !slices.Equal(page.Coins, want[owner]) {
				t.Fatal("wrong owner page", h, j, page)
			}
		}
		must(t, w.Close())
		t.Logf("height=%d ids=%d sender=%d receiver=%d elapsed=%s", h, ids+i, totals[i][0], totals[i][1], time.Since(started))
	}
}
