//go:build snapshot_scale

package qledger

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cometbft/cometbft/types"
)

func TestSnapshotWindowExactBytes(t *testing.T) {
	if testing.Short() {
		t.Skip("requires over 240,000 signed transfers")
	}
	started := time.Now()
	f, prev, sk, change := newSnapshotScale(t)
	state, _ := f.app.Store().Tip()
	// Chain the change outputs to add n permanent IDs and extra live coins.
	advance := func(n, extra int) *types.Block {
		t.Helper()
		txs := make([]types.Tx, n)
		for i := range txs {
			add := min(15, extra)
			txs[i], change = boundarySpend(t, sk, state.network, prev.Height+1, 1+add, change)
			extra -= add
		}
		prev = snapshotNext(t, f.app, prev, txs...)
		commitScaleBlock(t, f.app, prev)
		if prev.Height%256 == 0 {
			t.Logf("height=%d elapsed=%s", prev.Height, time.Since(started))
		}
		return prev
	}
	for left := 222968; left > 0; left -= 128 {
		advance(min(left, 128), 0)
	}
	for range 135 {
		advance(128, 1920)
	}
	advance(31, 459) // Height 1881 has 259,662 coins and 240,285 IDs.

	// For this signed fixture, framing, header, certificate and empty
	// journal cost 14,719 bytes. Add 94 per live coin, 34 per ID,
	// 5,392 per transfer in the row and 49 per additional output.
	advance(128, 1869)
	tail := []*types.Block{advance(128, 610), advance(0, 0), advance(0, 0)}
	var headers []*types.SignedHeader
	for _, b := range tail {
		headers = append(headers, f.signed(t, b, types.BlockIDFlagCommit))
	}
	w, err := f.app.SnapshotWindow(t.Context(), headers)
	appMust(t, err)
	if len(w.Rows) != 3 || w.Latest == nil || *w.Latest != 1884 || w.Tip != 1885 {
		t.Fatal("wrong signed byte window", w)
	}
	for i, size := range []int64{32 << 20, (32 << 20) + 1, 32_834_367} {
		r := w.Rows[i]
		t.Logf("height=%d coins=%d ids=%d required_bytes=%d fits_bytes=%t version=%d elapsed=%s",
			r.Height, r.LiveCoins, r.IDs, r.RequiredBytes, r.FitsBytes, r.Version, time.Since(started))
		if r.Height != int64(1882+i) || r.RequiredBytes != size || r.FitsBytes != (i != 1) ||
			!r.FitsCoins || r.Version != []int{2, 0, 2}[i] ||
			r.LiveCoins != []int64{261531, 262141, 262141}[i] || r.IDs != []int64{240413, 240541, 240541}[i] {
			t.Fatal("wrong signed capacity", r)
		}
	}

	// Replay the same suffix from the exact-limit file, avoiding two
	// additional full-history exports for the overflow and empty rows.
	dir := t.TempDir()
	base, db := filepath.Join(dir, "base"), filepath.Join(dir, "restored.db")
	pin := boundaryExport(t, f.app, base, headers[0], '2', 261531, 240413)
	genesis, _ := appProfile(t)
	appMust(t, RestoreSnapshot(db, genesis, base, pin))
	a := openRestored(t, db, pin)
	for _, b := range tail {
		commitScaleBlock(t, a, b)
	}
	got, err := a.SnapshotWindow(t.Context(), headers)
	appMust(t, err)
	if !reflect.DeepEqual(w, got) {
		t.Fatal("window changed after restoring the exact-limit file", got)
	}
	rejected := filepath.Join(dir, "oversized")
	if _, err := a.ExportSnapshot(rejected, headers[1]); !errors.Is(err, errSnapshotCapacity) {
		t.Fatal("expected a one-byte overflow", err)
	}
	if _, err := os.Lstat(rejected); !os.IsNotExist(err) {
		t.Fatal("published an oversized file", err)
	}
	later := filepath.Join(dir, "later")
	boundaryExport(t, a, later, headers[2], '2', 262141, 240541)
	for i, file := range []string{base, later} {
		st, err := os.Stat(file)
		appMust(t, err)
		if st.Size() != w.Rows[2*i].RequiredBytes {
			t.Fatal("export size differs from signed capacity", st.Size(), w.Rows[2*i])
		}
	}
}
