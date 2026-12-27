package qledger

import (
	"bytes"
	"maps"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func TestTrialRetainsAcceptedEdits(t *testing.T) {
	for _, resident := range []bool{false, true} {
		db := packedFixture(t, filepath.Join(t.TempDir(), "ledger"), resident)
		block := prepareCut(t, db)
		claim, spend := block.Transactions[0], block.Transactions[1]
		state, root := db.Tip()
		grant := utxo.Outpoint{TxID: digest("grant", state.network[:], make([]byte, 4))}
		coin, err := db.Lookup(grant)
		appMust(t, err)
		_, first := signLedger(t, state, grant, coin, 8)
		conflict, other := signLedger(t, state, grant, coin, 9)
		coin.First = block.Height
		coin.Value = utxo.AmountFromUint64(92)
		child, last := signLedger(t, state, first, coin, 3)
		appMust(t, db.db.View(func(tx *bolt.Tx) error {
			// Tip deliberately omits the store's resident index.
			state := db.tip.state
			appMust(t, db.pinned(tx))
			alternative := selection(state)
			if other == first || !alternative.accept(tx, conflict) {
				t.Fatal("expected a distinct valid spend of the same grant")
			}
			p := selection(state)
			reject := func(raw []byte) {
				t.Helper()
				before := p
				before.state.changes = maps.Clone(p.state.changes)
				for k, v := range before.state.changes {
					before.state.changes[k] = bytes.Clone(v)
				}
				if p.accept(tx, raw) || !reflect.DeepEqual(p, before) {
					t.Fatal("rejected candidate changed the proposal")
				}
			}
			reject(child)
			if !p.accept(tx, spend) {
				t.Fatal("rejected initial spend")
			}
			// Only the deleted input conflicts. The second ID is unused.
			reject(conflict)
			reject(spend)
			// Force a late collision after recording the ID and either
			// spending an input or advancing the claim slot.
			probe := p.claims
			output, err := probe.Accept(claim)
			appMust(t, err)
			for _, candidate := range []struct {
				raw []byte
				out utxo.Outpoint
			}{{child, last}, {claim, utxo.Outpoint{TxID: output.ID}}} {
				key := string(coinKey(candidate.out))
				p.state.changes[key] = coin.encode()
				reject(candidate.raw)
				delete(p.state.changes, key)
				if !p.accept(tx, candidate.raw) {
					t.Fatal("rejection consumed an input or claim slot")
				}
				reject(candidate.raw)
			}
			reject(spend)
			block.Transactions = [][]byte{spend, child, claim}
			result, changes, err := state.execute(tx, block)
			appMust(t, err)
			delete(changes, "H") // The block header is written only by execution.
			if result.live != p.state.live || !reflect.DeepEqual(p.state.changes, changes) ||
				p.remaining != utxo.MaxBlockInputs-3 ||
				p.size != utxo.MaxBlockTxBytes-len(spend)-len(child)-len(claim) {
				t.Fatal("selection diverged from independent execution")
			}
			return nil
		}))
		if _, got := db.Tip(); got != root {
			t.Fatal("selection published proposal edits")
		}
		appMust(t, db.Audit())
	}
}

func signedBenchmarkBlock(b *testing.B) (*Store, State, Block) {
	b.Helper()
	const count = utxo.MaxBlockInputs
	manifest := ledgerManifest(b)
	grant := bytes.Clone(manifest[headerSize : headerSize+grantSize])
	manifest = le.AppendUint32(manifest[:headerSize-4], count)
	manifest = append(manifest, bytes.Repeat(grant, count)...)
	db, err := CreatePacked(filepath.Join(b.TempDir(), "ledger"), manifest, true)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Fatal(err)
		}
	})
	state := db.tip.state
	txs := make([][]byte, count)
	for i := range txs {
		point := utxo.Outpoint{TxID: digest("grant", state.network[:], le.AppendUint32(nil, uint32(i)))}
		coin, err := db.Lookup(point)
		if err != nil {
			b.Fatal(err)
		}
		txs[i], _ = signLedger(b, state, point, coin, 8)
	}
	return db, state, ledgerBlock(state, time.Date(2000, 2, 29, 0, 0, 0, 0, time.UTC), txs...)
}

func BenchmarkTrialFullBlock(b *testing.B) {
	db, state, block := signedBenchmarkBlock(b)
	txs := block.Transactions
	b.ReportAllocs()
	err := db.db.View(func(tx *bolt.Tx) error {
		for b.Loop() {
			p := selection(state)
			for _, raw := range txs {
				if !p.accept(tx, raw) {
					b.Fatal("rejected an independent signed transfer")
				}
			}
			if p.remaining != 0 {
				b.Fatal("incomplete selection")
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
}

// Exercise the normal serial executor with the same signed inputs.
// Stop at the private edit set, before tree application or commit.
func BenchmarkForegroundExecution(b *testing.B) {
	db, state, block := signedBenchmarkBlock(b)
	const count = utxo.MaxBlockInputs
	b.ReportAllocs()
	err := db.db.View(func(tx *bolt.Tx) error {
		for b.Loop() {
			after, changes, err := state.execute(tx, block)
			if err != nil || after.height != 1 || len(changes) != 3*count+1 || changes["H"] == nil {
				b.Fatalf("invalid execution: %v, height %d, edits %d", err, after.height, len(changes))
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Audit(); err != nil {
		b.Fatal(err)
	}
}
