//go:build snapshot_scale

package qledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
)

type boundaryInput struct {
	point utxo.Outpoint
	coin  Coin
}

func commitScaleBlock(t *testing.T, a *Application, b *types.Block) {
	t.Helper()
	_, err := a.FinalizeBlock(t.Context(), signedRequest(t, a, b))
	appMust(t, err)
	_, err = a.Commit(t.Context(), nil)
	appMust(t, err)
}

func newSnapshotScale(t *testing.T) (walletFixture, *types.Block, *mldsa65.PrivateKey, boundaryInput) {
	t.Helper()
	f := makeWallet(t)
	a := f.app
	// The fixture has two live coins and five permanent IDs at height two.
	// A real reward claim adds one of each and matures in the next block.
	state, _ := a.Store().Tip()
	_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	claim, err := qclaims.Sign(sk, state.network, 0, state.counters.Redeemed[0], utxo.AmountFromUint64(1_000_000))
	appMust(t, err)
	var owners [4]utxo.Hash
	for i, v := range state.validators {
		owners[i] = v.Owner
	}
	batch := qclaims.New(state.network, 3, owners, state.counters, state.Totals())
	out, err := batch.Accept(claim)
	appMust(t, err)
	prev := snapshotNext(t, a, f.current, claim)
	commitScaleBlock(t, a, prev)
	change := boundaryInput{point: utxo.Outpoint{TxID: out.ID}}
	change.coin, err = a.Store().Lookup(change.point)
	appMust(t, err)
	return f, prev, sk, change
}

// Spend exactly one atom in fees. Keep the change in output zero and
// give every other output one atom. Sign each original coin in input order.
func boundarySpend(t *testing.T, sk *mldsa65.PrivateKey, network utxo.Hash, height int64, outputs int, inputs ...boundaryInput) (types.Tx, boundaryInput) {
	t.Helper()
	var sum utxo.Amount
	b := utxo.Body{NetworkID: network}
	for _, in := range inputs {
		b.Inputs = append(b.Inputs, in.point)
		var err error
		sum, err = sum.Add(in.coin.Value)
		appMust(t, err)
	}
	owner := inputs[0].coin.Owner
	change, err := sum.Sub(utxo.AmountFromUint64(uint64(outputs)))
	appMust(t, err)
	for range outputs {
		b.Outputs = append(b.Outputs, utxo.Output{Amount: utxo.AmountFromUint64(1), ConditionType: utxo.ConditionMLDSA65, OwnerID: owner})
	}
	b.Outputs[0].Amount = change
	raw, err := utxo.EncodeBody(b)
	appMust(t, err)
	body := append([]byte(magic), raw...)
	tx := body
	var w utxo.Witness
	sk.Public().(*mldsa65.PublicKey).Pack(&w.PublicKey)
	for i, in := range inputs {
		d := spendDigest(body, uint32(i), in.coin)
		appMust(t, mldsa65.SignTo(sk, d[:], []byte(spendContext), false, w.Signature[:]))
		tx = append(tx, w.PublicKey[:]...)
		tx = append(tx, w.Signature[:]...)
	}
	return tx, boundaryInput{utxo.Outpoint{TxID: digest("tx", body)}, Coin{Value: change, Owner: owner, First: height}}
}

// Check the count independently from the fixed record widths. Recompute
// the file pin after changing only the version to exercise canonicality.
func boundaryExport(t *testing.T, a *Application, file string, signed *types.SignedHeader, version byte, coins, ids int) utxo.Hash {
	t.Helper()
	started := time.Now()
	pin, err := a.ExportSnapshot(file, signed)
	appMust(t, err)
	raw, err := os.ReadFile(file)
	appMust(t, err)
	prefix := []byte("QNR2/SNAPSHOT/")
	if len(raw) > 32<<20 || sha256.Sum256(raw) != pin || !bytes.HasPrefix(raw, append(prefix, version, 0)) {
		t.Fatal("wrong snapshot envelope", signed.Height-1)
	}
	at := len(raw) - (coins*94 + 421 + ids*34) - 4
	if at < len(prefix)+2 || le.Uint32(raw[at:]) != uint32(coins+1+ids) {
		t.Fatal("wrong snapshot record count", signed.Height-1)
	}
	exportTime := time.Since(started)
	report := inspectFixture(t, ledgerManifest(t), file, pin)
	if report.Version != int(version-'0') || report.Height != signed.Height-1 ||
		report.LiveCoins != coins || report.IDs != ids || report.Records != coins+1+ids ||
		report.RemainingCoins != 262143-coins || report.RemainingBytes != 32<<20-len(raw) {
		t.Fatal("wrong capacity across version transition", signed.Height-1)
	}
	t.Logf("height=%d version=%c coins=%d ids=%d records=%d bytes=%d sha256=%x export=%s",
		signed.Height-1, version, coins, ids, coins+1+ids, len(raw), pin, exportTime)

	raw[len(prefix)] = '1' + '2' - version
	wrong := file + ".wrong"
	appMust(t, os.WriteFile(wrong, raw, 0600))
	if _, err := ReadSnapshot(wrong, ledgerManifest(t), sha256.Sum256(raw)); err == nil {
		t.Fatal("accepted a noncanonical version", signed.Height-1)
	}
	appMust(t, os.Remove(wrong))
	return pin
}

func TestSnapshotWindowSameBlockConsolidation(t *testing.T) {
	f, prev, sk, change := newSnapshotScale(t)
	state, _ := f.app.Store().Tip()
	height := prev.Height + 1
	split, first := boundarySpend(t, sk, state.network, height, 16, change)
	inputs := []boundaryInput{first}
	for i := uint32(1); i < 16; i++ {
		in := first
		in.point.Index = i
		in.coin.Value = utxo.AmountFromUint64(1)
		inputs = append(inputs, in)
	}
	join, _ := boundarySpend(t, sk, state.network, height, 1, inputs...)
	last := snapshotNext(t, f.app, prev, split, join)
	commitScaleBlock(t, f.app, last)
	// Undo the consolidation before removing the sixteen intermediate
	// outputs. The committed state only has three live coins.
	w := compareWindowExports(t, f.app, []*types.SignedHeader{
		f.signed(t, prev, types.BlockIDFlagCommit),
		f.signed(t, last, types.BlockIDFlagCommit),
	})
	if w.Rows[0].LiveCoins != 2 || w.Rows[0].IDs != 5 || w.Rows[1].LiveCoins != 3 || w.Rows[1].IDs != 6 {
		t.Fatal("incorrect claim or same-block consolidation", w)
	}
}

func TestSnapshotVersionTransitions(t *testing.T) {
	if testing.Short() {
		t.Skip("requires a full audit of over 245,000 live coins")
	}
	export := os.Getenv("QBTC_SNAPSHOT_BOUNDARY_DIR")
	if export != "" {
		// Never reuse the destination or expose a database or signing keys.
		appMust(t, os.Mkdir(export, 0700))
	}
	f, prev, sk, change := newSnapshotScale(t)
	a := f.app
	state, _ := a.Store().Tip()
	// One input and 16 outputs increase the count by 16 including the
	// permanent ID. 10 + 16,383 * 16 + 6 reaches exactly 262,144.
	for i := range 128 {
		txs := make([]types.Tx, 128)
		for j := range txs {
			width := 16
			if i == 127 && j == 127 {
				width = 6
			}
			txs[j], change = boundarySpend(t, sk, state.network, prev.Height+1, width, change)
		}
		prev = snapshotNext(t, a, prev, txs...)
		commitScaleBlock(t, a, prev)
	}
	dir := t.TempDir()
	single, fresh := boundarySpend(t, sk, state.network, prev.Height+1, 1, change)
	next := snapshotNext(t, a, prev, single)
	first := f.signed(t, next, types.BlockIDFlagCommit)
	v1 := boundaryExport(t, a, filepath.Join(dir, "first"), first, '1', 245753, 16390)
	commitScaleBlock(t, a, next)

	// One additional ID requires v2. Consolidating three inputs to one
	// output then drops the count by one despite adding another ID.
	inputs := []boundaryInput{fresh}
	for _, i := range []uint32{1, 2} {
		p := utxo.Outpoint{TxID: change.point.TxID, Index: i}
		c, err := a.Store().Lookup(p)
		appMust(t, err)
		inputs = append(inputs, boundaryInput{p, c})
	}
	merge, merged := boundarySpend(t, sk, state.network, next.Height+1, 1, inputs...)
	last := snapshotNext(t, a, next, merge)
	file, db := filepath.Join(dir, "large"), filepath.Join(dir, "restored.db")
	v2 := boundaryExport(t, a, file, f.signed(t, last, types.BlockIDFlagCommit), '2', 245753, 16391)

	genesis, _ := appProfile(t)
	appMust(t, RestoreSnapshot(db, genesis, file, v2))
	if bad, err := OpenSnapshotApplication(db, genesis, v1); err == nil {
		bad.Close()
		t.Fatal("reopened a v2 database under the older v1 pin")
	}
	restored := openRestored(t, db, v2)
	if _, err := restored.ExportSnapshot(file+".old", first); err == nil {
		t.Fatal("re-exported below the restored base")
	}
	if _, err := restored.CheckDecision(signedRequest(t, a, prev)); !errors.Is(err, utxo.ErrHeight) {
		t.Fatal("unexpected historical decision below the restored base", err)
	}
	applyBoth(t, a, restored, last)
	appMust(t, restored.Close())
	restored = openRestored(t, db, v2)
	if coin, err := restored.Store().Lookup(merged.point); err != nil || coin != merged.coin {
		t.Fatal("consolidation lost after restart", err)
	}
	empty := snapshotNext(t, a, last)
	after := f.signed(t, empty, types.BlockIDFlagCommit)
	later := boundaryExport(t, restored, filepath.Join(dir, "later"), after, '1', 245751, 16392)
	control, err := a.ExportSnapshot(filepath.Join(dir, "control"), after)
	appMust(t, err)
	if later != control || later == v1 {
		t.Fatal("later v1 snapshot failed to reproduce the full journal")
	}
	if export != "" {
		for name, pin := range map[string]utxo.Hash{"first": v1, "large": v2, "later": later} {
			data, err := os.ReadFile(filepath.Join(dir, name))
			appMust(t, err)
			if sha256.Sum256(data) != pin {
				t.Fatal("changed transition fixture", name)
			}
			appMust(t, writeSnapshotFile(filepath.Join(export, name+".snap"), data))
		}
	}
	appMust(t, restored.Close())
	commitScaleBlock(t, a, empty) // Honor the empty successor already signed for height 134.
	transitions, err := a.SnapshotWindow(t.Context(), []*types.SignedHeader{
		first, f.signed(t, last, types.BlockIDFlagCommit), after,
	})
	appMust(t, err)
	if len(transitions.Rows) != 3 {
		t.Fatal("incomplete version window")
	}
	for i, name := range []string{"first", "large", "later"} {
		st, err := os.Stat(filepath.Join(dir, name))
		appMust(t, err)
		row := transitions.Rows[i]
		if row.Height != 131+int64(i) || row.Version != []int{1, 2, 1}[i] || row.RequiredBytes != st.Size() {
			t.Fatal("version or size mismatch", row)
		}
	}
	checkSnapshotCoinWindow(t, f, empty, sk, merged)
}

func checkSnapshotCoinWindow(t *testing.T, f walletFixture, prev *types.Block, sk *mldsa65.PrivateKey, change boundaryInput) {
	t.Helper()
	a := f.app
	state, _ := a.Store().Tip()
	// 245,751 + 1,092 * 15 + 12 reaches the inclusive live coin limit.
	for left := 1093; left > 0; {
		txs := make([]types.Tx, min(128, left))
		for j := range txs {
			left--
			width := 16
			if left == 0 {
				width = 13
			}
			txs[j], change = boundarySpend(t, sk, state.network, prev.Height+1, width, change)
		}
		prev = snapshotNext(t, a, prev, txs...)
		commitScaleBlock(t, a, prev)
	}
	split, fresh := boundarySpend(t, sk, state.network, prev.Height+1, 2, change)
	over := snapshotNext(t, a, prev, split)
	first := f.signed(t, over, types.BlockIDFlagCommit)
	dir := t.TempDir()
	base, db := filepath.Join(dir, "base"), filepath.Join(dir, "window.db")
	pin := boundaryExport(t, a, base, first, '2', 262143, 17485)
	genesis, _ := appProfile(t)
	appMust(t, RestoreSnapshot(db, genesis, base, pin))
	restored := openRestored(t, db, pin)
	applyBoth(t, a, restored, over)
	overRow := len(a.store.tip.row)

	// Spend both split outputs and one earlier coin to regain one free slot.
	inputs := []boundaryInput{fresh}
	for _, source := range []boundaryInput{fresh, change} {
		p := utxo.Outpoint{TxID: source.point.TxID, Index: 1}
		c, err := a.Store().Lookup(p)
		appMust(t, err)
		inputs = append(inputs, boundaryInput{p, c})
	}
	merge, merged := boundarySpend(t, sk, state.network, over.Height+1, 1, inputs...)
	back := snapshotNext(t, a, over, merge)
	applyBoth(t, a, restored, back)
	headers := []*types.SignedHeader{first, f.signed(t, back, types.BlockIDFlagCommit)}
	w, err := restored.SnapshotWindow(t.Context(), headers)
	appMust(t, err)
	cert, err := headers[1].ToProto().Marshal()
	appMust(t, err)
	overBytes := int64(164 + 421 + 262144*94 + 17486*34 + overRow + len(cert))
	if w.Latest == nil || *w.Latest != 143 || len(w.Rows) != 2 || w.Rows[1].FitsCoins || w.Rows[1].RequiredBytes != overBytes {
		t.Fatal("lost the last usable base before consolidation", w)
	}
	only, err := restored.SnapshotWindow(t.Context(), headers[1:])
	appMust(t, err)
	if only.Latest != nil || !reflect.DeepEqual(only.Rows, w.Rows[1:]) {
		t.Fatal("selected a height outside the over-limit window", only)
	}
	t.Logf("height=144 coins=262144 ids=17486 required_bytes=%d latest_fitting_height=%d", overBytes, *w.Latest)
	rejected := filepath.Join(dir, "oversized")
	if _, err := restored.ExportSnapshot(rejected, headers[1]); !errors.Is(err, errSnapshotCapacity) {
		t.Fatal("unexpected live coin overflow result", err)
	}
	if _, err := restored.ExportPagedSnapshot(rejected, headers[1]); !errors.Is(err, errPagedCapacity) {
		t.Fatal("wrong paged live coin capacity result", err)
	}
	if _, err := os.Lstat(rejected); !os.IsNotExist(err) {
		t.Fatal("published an oversized snapshot", err)
	}
	appMust(t, restored.Close())
	restored = openRestored(t, db, pin)
	if coin, err := restored.Store().Lookup(merged.point); err != nil || coin != merged.coin {
		t.Fatal("lost the merged coin on restart", err)
	}
	tip := snapshotNext(t, a, back)
	applyBoth(t, a, restored, tip)
	headers = append(headers, f.signed(t, tip, types.BlockIDFlagCommit))
	full, err := a.SnapshotWindow(t.Context(), headers)
	appMust(t, err)
	got, err := restored.SnapshotWindow(t.Context(), headers)
	appMust(t, err)
	if !reflect.DeepEqual(full, got) || got.Tip != 146 || got.Latest == nil || *got.Latest != 145 ||
		len(got.Rows) != 3 || !reflect.DeepEqual(w.Rows, got.Rows[:2]) {
		t.Fatal("snapshot window diverged across recovery", full, got)
	}
	later := filepath.Join(dir, "later")
	end := boundaryExport(t, restored, later, headers[2], '2', 262142, 17487)
	control, err := a.ExportSnapshot(filepath.Join(dir, "control"), headers[2])
	appMust(t, err)
	if end != control {
		t.Fatal("consolidated export differs from full history")
	}
	for i, want := range []struct {
		coins int64
		file  string
		v     int
	}{{262143, base, 2}, {262144, "", 0}, {262142, later, 2}} {
		r := got.Rows[i]
		if r.Height != int64(143+i) || r.LiveCoins != want.coins || r.IDs != int64(17485+i) ||
			r.Records != want.coins+r.IDs+1 || !r.FitsBytes || r.FitsCoins != (want.file != "") ||
			r.Version != want.v || r.AppHash != hex.EncodeToString(headers[i].AppHash) ||
			r.ResultsHash != hex.EncodeToString(headers[i].LastResultsHash) {
			t.Fatal("wrong signed capacity at the live coin boundary", r)
		}
		if want.file != "" {
			st, err := os.Stat(want.file)
			appMust(t, err)
			if r.RequiredBytes != st.Size() {
				t.Fatal("window differs from actual file size", r)
			}
		}
	}
}
