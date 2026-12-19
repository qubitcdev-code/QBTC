//go:build snapshot_scale

package qledger

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
)

func TestPagedSnapshotBeyondLegacyLimits(t *testing.T) {
	started := time.Now()
	ids := 1_049_000
	if testing.Short() {
		ids = 518
	}
	export := os.Getenv("QBTC_PAGED_FIXTURE_DIR")
	if export != "" {
		if _, err := os.Lstat(export); !os.IsNotExist(err) {
			t.Fatal("expected a new fixture directory", err)
		}
	}
	f, prev, sk, change := newSnapshotScale(t)
	a := f.app
	s, _ := a.Store().Tip()
	// The first claim alone cannot fund a million fees. Claim another
	// million atoms and consolidate at maturity to keep three live coins.
	var owners [4]utxo.Hash
	for i, v := range s.validators {
		owners[i] = v.Owner
	}
	claim, err := qclaims.Sign(sk, s.network, 0, s.counters.Redeemed[0], utxo.AmountFromUint64(2_000_000))
	appMust(t, err)
	batch := qclaims.New(s.network, 4, owners, s.counters, s.Totals())
	out, err := batch.Accept(claim)
	appMust(t, err)
	advance := func(txs ...types.Tx) {
		t.Helper()
		prev = snapshotNext(t, a, prev, txs...)
		commitScaleBlock(t, a, prev)
	}
	advance(claim)
	second := boundaryInput{point: utxo.Outpoint{TxID: out.ID}}
	second.coin, err = a.Store().Lookup(second.point)
	appMust(t, err)
	merge, change := boundarySpend(t, sk, s.network, 5, 1, change, second)
	advance(merge)
	// Two grants, three initial transfers, two claims and the merge.
	for left := ids - 8; left > 0; left -= utxo.MaxBlockInputs {
		txs := make([]types.Tx, min(left, utxo.MaxBlockInputs))
		for i := range txs {
			txs[i], change = boundarySpend(t, sk, s.network, prev.Height+1, 1, change)
		}
		advance(txs...)
		if prev.Height%1024 == 0 {
			t.Logf("height=%d elapsed=%s", prev.Height, time.Since(started))
		}
	}
	advance() // The signed base block contains no transactions.
	base := prev.Height
	raw, err := SignOne(sk, s.network, change.point, change.coin, owners[1], utxo.AmountFromUint64(1))
	appMust(t, err)
	advance(raw)
	payment := prev
	advance()
	headers := []*types.SignedHeader{f.signed(t, payment, types.BlockIDFlagCommit), f.signed(t, prev, types.BlockIDFlagCommit)}
	t.Logf("base=%d ids=%d prepare=%s", base, ids, time.Since(started))

	ctx := t.Context()
	w, err := a.PagedSnapshotWindow(ctx, headers)
	appMust(t, err)
	old, err := a.SnapshotWindow(ctx, headers)
	appMust(t, err)
	if len(w.Rows) != 2 || len(old.Rows) != 2 || w.Latest == nil || *w.Latest != base+1 || w.MaxIDs != 2097152 || w.MaxBytes != 96<<20 ||
		(old.Latest != nil) != testing.Short() || old.Latest != nil && *old.Latest != base+1 {
		t.Fatal("wrong fitting heights", w, old)
	}
	for i, r := range w.Rows {
		o := old.Rows[i]
		if r.Height != base+int64(i) || r.IDs != int64(ids+i) || r.LiveCoins != 3 || r.Records != r.IDs+4 ||
			r.Version != 3 || !r.FitsBytes || !r.FitsCoins || r.FitsIDs == nil || !*r.FitsIDs || r.RequiredBytes != o.RequiredBytes+8-2*r.IDs ||
			r.AppHash != o.AppHash || r.ResultsHash != o.ResultsHash || !o.FitsCoins || o.FitsBytes != testing.Short() ||
			testing.Short() && o.Version != 1 || !testing.Short() && (o.Version != 0 || o.RequiredBytes <= 32<<20 || r.Records <= 1<<20) {
			t.Fatal("unexpected paged or legacy capacity", r, o)
		}
		t.Logf("height=%d coins=%d ids=%d pages=%d records=%d legacy_bytes=%d paged_bytes=%d",
			r.Height, r.LiveCoins, r.IDs, (r.IDs+32767)/32768, r.Records, o.RequiredBytes, r.RequiredBytes)
	}
	dir := t.TempDir()
	manifest := ledgerManifest(t)
	first, later := filepath.Join(dir, "first.snap"), filepath.Join(dir, "later.snap")
	write := func(app *Application, file string, i int) utxo.Hash {
		t.Helper()
		begin := time.Now()
		pin, err := app.ExportPagedSnapshot(file, headers[i])
		appMust(t, err)
		elapsed := time.Since(begin)
		report := inspectFixture(t, manifest, file, pin)
		r := w.Rows[i]
		if report.Version != 3 || report.Height != r.Height || report.Root != r.AppHash || report.Results != r.ResultsHash ||
			report.IDPages != (ids+i+32767)/32768 || report.MaxIDs != 2097152 || report.RemainingIDs == nil || *report.RemainingIDs != 2097152-ids-i ||
			report.LiveCoins != 3 || report.IDs != ids+i || int64(report.Bytes) != r.RequiredBytes {
			t.Fatal("inspection disagrees with the signed window", report, r)
		}
		t.Logf("file=%s version=%d bytes=%d sha256=%x export=%s inspect=%s",
			filepath.Base(file), report.Version, report.Bytes, pin, elapsed, time.Since(begin)-elapsed)
		return pin
	}
	pin := write(a, first, 0)
	genesis, _ := appProfile(t)
	db := filepath.Join(dir, "restored.db")
	begin := time.Now()
	appMust(t, RestoreSnapshot(db, genesis, first, pin))
	recovered := openRestored(t, db, pin)
	commitScaleBlock(t, recovered, payment)
	commitScaleBlock(t, recovered, prev)
	appMust(t, recovered.Close())
	recovered = openRestored(t, db, pin)
	t.Logf("restore_replay_reopen=%s", time.Since(begin))
	other, err := recovered.PagedSnapshotWindow(ctx, headers)
	appMust(t, err)
	want, root := a.Store().Tip()
	got, replayed := recovered.Store().Tip()
	balances, err := recovered.Store().Balances()
	appMust(t, err)
	if !reflect.DeepEqual(w, other) || root != replayed || !bytes.Equal(want.header(), got.header()) ||
		len(balances) != 2 || balances[owners[0]] != utxo.AmountFromUint64(84) || balances[owners[1]] != change.coin.Value {
		t.Fatal("reopened execution or balances diverged", balances)
	}
	begin = time.Now()
	reexport := filepath.Join(dir, "again.snap")
	again, err := recovered.ExportPagedSnapshot(reexport, headers[0])
	appMust(t, err)
	original, err := os.ReadFile(first)
	appMust(t, err)
	repeated, err := os.ReadFile(reexport)
	appMust(t, err)
	if again != pin || !bytes.Equal(original, repeated) {
		t.Fatal("restored base bytes changed")
	}
	t.Logf("reexport=%s", time.Since(begin))
	if !testing.Short() {
		oldFile := filepath.Join(dir, "legacy")
		if _, err := recovered.ExportSnapshot(oldFile, headers[0]); !errors.Is(err, errSnapshotCapacity) {
			t.Fatal("automatic promotion or wrong legacy capacity result", err)
		}
		if _, err := os.Lstat(oldFile); !os.IsNotExist(err) {
			t.Fatal("published legacy file on overflow", err)
		}
		t.Logf("legacy export refused at height %d without publication", base)
	}
	nextPin := write(recovered, later, 1)
	appMust(t, recovered.Close())

	begin = time.Now()
	reader, err := ReadSnapshot(later, manifest, nextPin)
	appMust(t, err)
	t.Logf("read=%s", time.Since(begin))
	begin = time.Now()
	client, initial, err := FollowSnapshot(first, manifest, pin)
	appMust(t, err)
	defer client.Close()
	if initial.Coins[change.point] != change.coin || len(initial.Coins) != 3 {
		t.Fatal("wrong historical output")
	}
	delta, err := client.Advance(ctx, payment, headers[1])
	appMust(t, err)
	for _, d := range delta {
		if d.Spent {
			delete(initial.Coins, d.Point)
		} else {
			initial.Coins[d.Point] = d.Coin
		}
	}
	if len(delta) != 2 || !maps.Equal(initial.Coins, reader.Coins) || !client.head.Commit.BlockID.Equals(reader.Successor.Commit.BlockID) {
		t.Fatal("following wallet disagrees with the next signed snapshot")
	}
	appMust(t, client.Close())
	t.Logf("follow=%s total=%s manifest_sha256=%x", time.Since(begin), time.Since(started), sha256.Sum256(manifest))
	if export != "" {
		// Only verified public fixtures may leave the temporary test home.
		appMust(t, os.Mkdir(export, 0700))
		for file, expected := range map[string]utxo.Hash{first: pin, later: nextPin} {
			data, err := os.ReadFile(file)
			appMust(t, err)
			if sha256.Sum256(data) != expected {
				t.Fatal("changed public fixture", file)
			}
			appMust(t, writeSnapshotFile(filepath.Join(export, filepath.Base(file)), data))
		}
		appMust(t, writeSnapshotFile(filepath.Join(export, "manifest.bin"), manifest))
	}
}
