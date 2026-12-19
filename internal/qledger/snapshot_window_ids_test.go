//go:build snapshot_scale

package qledger

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

// Keep only three live coins. Even empty blocks eventually cannot fit the
// permanent IDs in a portable file. The signed suffix must still replay.
func TestSnapshotWindowPermanentIDs(t *testing.T) {
	baseIDs, finalIDs := 986_000, 991_024
	if testing.Short() {
		baseIDs, finalIDs = 262, 518
	}
	f, prev, sk, change := newSnapshotScale(t)
	state, _ := f.app.Store().Tip()
	a := f.app
	next := func(n int) *types.Block {
		t.Helper()
		txs := make(types.Txs, n)
		for i := range txs {
			txs[i], change = boundarySpend(t, sk, state.network, prev.Height+1, 1, change)
		}
		return snapshotNext(t, a, prev, txs...)
	}
	// Two grants, three transfers and the claim account for the first six IDs.
	for left := baseIDs - 6; left > 0; left -= utxo.MaxBlockInputs {
		prev = next(min(left, utxo.MaxBlockInputs))
		commitScaleBlock(t, a, prev)
		if prev.Height%512 == 0 {
			t.Logf("committed height %d", prev.Height)
		}
	}
	prev = next(0)
	commitScaleBlock(t, a, prev)
	base := prev.Height
	file := filepath.Join(t.TempDir(), "base")
	prev = next(utxo.MaxBlockInputs)
	signed := f.signed(t, prev, types.BlockIDFlagCommit)
	t.Logf("exporting height %d with %d IDs", base, baseIDs)
	pin, err := a.ExportSnapshot(file, signed)
	appMust(t, err)
	info := inspectFixture(t, ledgerManifest(t), file, pin)
	if info.IDs != baseIDs || info.LiveCoins != 3 {
		t.Fatal("wrong checkpoint counts")
	}
	genesis, _ := appProfile(t)
	db := file + ".db"
	appMust(t, RestoreSnapshot(db, genesis, file, pin))
	recovered := openRestored(t, db, pin)
	var headers []*types.SignedHeader
	appendBlock := func() {
		t.Helper()
		commitScaleBlock(t, a, prev)
		commitScaleBlock(t, recovered, prev)
		headers = append(headers, f.signed(t, prev, types.BlockIDFlagCommit))
	}
	appendBlock()
	for left := finalIDs - baseIDs - utxo.MaxBlockInputs; left > 0; left -= utxo.MaxBlockInputs {
		prev = next(min(left, utxo.MaxBlockInputs))
		appendBlock()
	}
	// Two empty blocks allow measuring a final empty row with a signed successor.
	for range 2 {
		prev = next(0)
		appendBlock()
	}
	window, err := a.SnapshotWindow(t.Context(), headers)
	appMust(t, err)
	appMust(t, recovered.Close())
	recovered = openRestored(t, db, pin)
	other, err := recovered.SnapshotWindow(t.Context(), headers)
	appMust(t, err)
	if !reflect.DeepEqual(window, other) || len(window.Rows) != len(headers) || window.Latest == nil {
		t.Fatal("different replay window")
	}
	first, last := window.Rows[0], window.Rows[len(window.Rows)-1]
	if first.Height != base || first.RequiredBytes != int64(info.Bytes) || first.Version != info.Version ||
		last.IDs != int64(finalIDs) || last.LiveCoins != 3 || !last.FitsCoins || last.Height != prev.Height-1 {
		t.Fatal(first, last)
	}
	t.Logf("first %+v last %+v latest %d", first, last, *window.Latest)
	if !testing.Short() {
		if *window.Latest != base || last.IDs*34+421 <= maxSnapshotSize {
			t.Fatal("incorrect last fitting height")
		}
		for _, r := range window.Rows[1:] {
			if r.FitsBytes || !r.FitsCoins || r.Version != 0 {
				t.Fatal("over-limit row", r)
			}
		}
		none, err := recovered.SnapshotWindow(t.Context(), headers[1:])
		appMust(t, err)
		if none.Latest != nil {
			t.Fatal("reported a fitting checkpoint after the byte limit")
		}
		if _, err := recovered.ExportSnapshot(file+".large", headers[len(headers)-1]); !errors.Is(err, errSnapshotCapacity) {
			t.Fatal(err)
		}
		if _, err := os.Lstat(file + ".large"); !os.IsNotExist(err) {
			t.Fatal("published oversized file", err)
		}
	} else if *window.Latest != last.Height {
		t.Fatal("short fixture must fit")
	}
	// The failed export does not prevent the next spend or change its result.
	prev = next(1)
	commitScaleBlock(t, a, prev)
	commitScaleBlock(t, recovered, prev)
	matchApplications(t, a, recovered)
	if coin, err := recovered.Store().Lookup(change.point); err != nil || coin != change.coin {
		t.Fatal("missing later spend", err)
	}
}
