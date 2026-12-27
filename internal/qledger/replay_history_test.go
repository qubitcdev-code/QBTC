package qledger

import (
	"bytes"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	bolt "go.etcd.io/bbolt"
)

// Claim at height 3, then spend that output while reusing height 3's
// decode slot. Two transfers per block make both parities compressible.
func TestRowBufferSignedReplay(t *testing.T) {
	for name, byHeight := range map[string]bool{"packed": false, "height": true} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "ledger")
			if byHeight {
				appMust(t, heightFixture(t, path).Close())
			} else {
				appMust(t, packedFixture(t, path, true).Close())
			}
			app := testApplication(t, path)
			_, init := appProfile(t)
			_, err := app.InitChain(t.Context(), init)
			appMust(t, err)
			s := app.Store()
			state, _ := s.Tip()
			var signed [][][]byte
			step := func(txs ...[]byte) {
				t.Helper()
				b := ledgerBlock(state, init.Time.Add(time.Duration(state.height)*time.Second), txs...)
				_, err := app.FinalizeBlock(t.Context(), appRequest(app, b))
				appMust(t, err)
				_, err = app.Commit(t.Context(), nil)
				appMust(t, err)
				state, _ = s.Tip()
				signed = append(signed, txs)
			}
			a := utxo.AmountFromUint64
			owner := state.validators[0].Owner
			point := utxo.Outpoint{TxID: digest("grant", state.network[:], make([]byte, 4))}
			value, first := uint64(100), int64(1)
			spend := func(fee uint64) []byte {
				t.Helper()
				raw, next := signLedger(t, state, point, Coin{a(value), owner, first}, fee)
				point, value, first = next, value-fee, state.height+1
				return raw
			}
			step(spend(8))
			step(spend(4), spend(4))
			_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
			claim, err := qclaims.Sign(sk, state.network, 0, a(0), a(10))
			appMust(t, err)
			step(claim, spend(4), spend(4))
			step(spend(4), spend(4))
			body := claim[:len(claim)-mldsa65.PublicKeySize-mldsa65.SignatureSize]
			claimed := utxo.Outpoint{TxID: digest("claim-id", body)}
			payment, paid := signLedger(t, state, claimed, Coin{a(9), owner, 4}, 4)
			step(payment, spend(4))
			step()
			if state.Live() != a(70) || state.Totals().Burned != a(25) ||
				state.Counters().Fees != [4]utxo.Amount{a(4), a(4), a(4), a(4)} || state.Counters().Redeemed[0] != a(10) {
				t.Fatal("unexpected signed fixture accounting")
			}
			balances, err := s.Balances()
			appMust(t, err)

			// Force the original serial walk and an independent reconstruction.
			genesis, err := New(s.manifest)
			appMust(t, err)
			control, err := bolt.Open(filepath.Join(dir, "control.db"), 0600, nil)
			appMust(t, err)
			want, err := s.replay(*genesis, s.tip.state.index, nil, control)
			appMust(t, control.Close())
			appMust(t, err)
			if want.root != s.tip.root || want.chain != s.tip.chain || want.state.Validators() != state.Validators() ||
				!bytes.Equal(want.state.header(), state.header()) || !bytes.Equal(want.row, s.tip.row) ||
				!bytes.Equal(want.encoded, s.tip.encoded) {
				t.Fatal("serial replay differs from committed history")
			}
			appMust(t, app.Close())

			reopened, err := OpenReplica(path, ledgerManifest(t), utxo.Hash{})
			appMust(t, err)
			defer reopened.Close()
			got := reopened.tip
			if !reopened.ResidentIndex() || !reopened.PackedJournal() || reopened.HeightJournal() != byHeight ||
				got.root != want.root || got.chain != want.chain || got.state.Validators() != want.state.Validators() ||
				!bytes.Equal(got.state.header(), want.state.header()) ||
				!bytes.Equal(got.row, want.row) || !bytes.Equal(got.encoded, want.encoded) {
				t.Fatal("reopened checkpoint differs from serial replay")
			}
			actual, err := reopened.Balances()
			appMust(t, err)
			if !maps.Equal(actual, balances) {
				t.Fatal("balances changed after restart")
			}
			if _, err := reopened.Lookup(claimed); !errors.Is(err, utxo.ErrInput) {
				t.Fatalf("spent claim returned %v", err)
			}
			for p, amount := range map[utxo.Outpoint]uint64{point: 64, paid: 5} {
				coin, err := reopened.Lookup(p)
				if err != nil || coin != (Coin{a(amount), owner, 5}) {
					t.Fatalf("unexpected recovered coin %v: %v", coin, err)
				}
			}
			appMust(t, reopened.Audit())
			checkSignedReplaySlots(t, reopened, signed)
		})
	}
}

func checkSignedReplaySlots(t *testing.T, s *Store, signed [][][]byte) {
	t.Helper()
	appMust(t, s.db.View(func(tx *bolt.Tx) error {
		scan, err := rowBufferScan(tx)
		appMust(t, err)
		for h := int64(2); h <= 6; h++ {
			key := heightKey(h)
			raw, err := scan.rows.raw(key, scan.rows.Get(key))
			appMust(t, err)
			if h < 6 && raw[0] != rowS2 {
				t.Fatalf("expected compressed height %d", h)
			}
			if h == 6 && (raw[0] != rowLiteral || &s.tip.row[0] == &raw[rowHeader] || &s.tip.encoded[0] == &raw[0]) {
				t.Fatal("expected a detached literal checkpoint")
			}
		}
		var slots [2]*byte
		var literal *byte
		var seen int
		last, err := scan.readAhead(1, utxo.Hash{}, func(b Block, row []byte, _ utxo.Hash) error {
			if seen >= len(signed) || int(b.Height) != seen+1 || !slices.EqualFunc(b.Transactions, signed[seen], bytes.Equal) {
				t.Fatalf("signed transactions changed at height %d", b.Height)
			}
			seen++
			// Compare addresses only. Earlier contents expire at callback return.
			i := b.Height & 1
			switch b.Height {
			case 6:
				literal = &row[0]
			case 2, 3:
				slots[i] = &row[0]
			case 4, 5:
				if slots[0] == slots[1] || slots[i] != &row[0] {
					t.Fatalf("height %d did not reuse its own slot", b.Height)
				}
			}
			return nil
		})
		appMust(t, err)
		if seen != len(signed) || !bytes.Equal(last, s.tip.row) {
			t.Fatal("incomplete signed history or wrong final row")
		}
		if len(last) == 0 || literal == nil || &last[0] == literal {
			t.Fatal("terminal literal still borrows the callback row")
		}
		return nil
	}))
}
