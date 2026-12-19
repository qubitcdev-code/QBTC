//go:build snapshot_scale

package qledger

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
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

func TestSnapshotVersionTransitions(t *testing.T) {
	if testing.Short() {
		t.Skip("requires a full audit of over 245,000 live coins")
	}
	export := os.Getenv("QBTC_SNAPSHOT_BOUNDARY_DIR")
	if export != "" {
		// Never reuse the destination or expose a database or signing keys.
		appMust(t, os.Mkdir(export, 0700))
	}
	f := makeWallet(t)
	a := f.app
	commit := func(b *types.Block) {
		t.Helper()
		_, err := a.FinalizeBlock(t.Context(), signedRequest(t, a, b))
		appMust(t, err)
		_, err = a.Commit(t.Context(), nil)
		appMust(t, err)
	}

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
	commit(prev)
	change := boundaryInput{point: utxo.Outpoint{TxID: out.ID}}
	change.coin, err = a.Store().Lookup(change.point)
	appMust(t, err)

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
		commit(prev)
	}
	dir := t.TempDir()
	single, fresh := boundarySpend(t, sk, state.network, prev.Height+1, 1, change)
	next := snapshotNext(t, a, prev, single)
	first := f.signed(t, next, types.BlockIDFlagCommit)
	v1 := boundaryExport(t, a, filepath.Join(dir, "first"), first, '1', 245753, 16390)
	commit(next)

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
	after := f.signed(t, snapshotNext(t, a, last), types.BlockIDFlagCommit)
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
}
