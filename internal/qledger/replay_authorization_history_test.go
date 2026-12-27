package qledger

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	bolt "go.etcd.io/bbolt"
)

// Each payment spends its predecessor, including across block boundaries.
// Exercise both an exact threshold and a larger group, then reuse the first
// row's decode slot for a third group ending in a claim.
func signedAuthorizationHistory(t *testing.T, path string, mode openMode) *Application {
	t.Helper()
	db, err := openStore(path, ledgerManifest(t), utxo.Hash{}, mode)
	appMust(t, err)
	appMust(t, db.Close())
	app := testApplication(t, path)
	_, init := appProfile(t)
	_, err = app.InitChain(t.Context(), init)
	appMust(t, err)
	s := app.Store()
	state, _ := s.Tip()
	a := utxo.AmountFromUint64
	point := utxo.Outpoint{TxID: digest("grant", state.network[:], make([]byte, 4))}
	coin, err := s.Lookup(point)
	appMust(t, err)
	for _, n := range []int{32, 34, 32} {
		txs := make([][]byte, n)
		for i := range txs {
			txs[i], point = signLedger(t, state, point, coin, 1)
			coin.Value, err = coin.Value.Sub(a(1))
			appMust(t, err)
			coin.First = state.height + 1
		}
		if state.height == 2 {
			_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
			claim, err := qclaims.Sign(sk, state.network, 0, a(0), a(2))
			appMust(t, err)
			txs = append(txs, claim)
		}
		b := ledgerBlock(state, init.Time.Add(time.Duration(state.height)*time.Second), txs...)
		_, err = app.FinalizeBlock(t.Context(), appRequest(app, b))
		appMust(t, err)
		_, err = app.Commit(t.Context(), nil)
		appMust(t, err)
		state, _ = s.Tip()
		actual, err := s.Lookup(point)
		if err != nil || actual != coin || state.height != b.Height {
			t.Fatalf("wrong dependent output at %d: %v", b.Height, err)
		}
	}
	// Burn 32 + 18 + 16 transfer atoms and one claim atom. The final
	// payment has two atoms, the other grant and the claim one each.
	if coin.Value != a(2) || state.Live() != a(4) || state.Totals().Burned != a(67) ||
		state.Counters().Fees != [4]utxo.Amount{a(8), a(8), a(8), a(8)} ||
		state.Counters().Redeemed != [4]utxo.Amount{a(2)} {
		t.Fatal("incorrect payment or claim accounting")
	}
	return app
}

// A non-nil scratch database forces the ordinary serial execution path.
func serialAuthorizationReplay(t *testing.T, s *Store) (checkpoint, error) {
	t.Helper()
	g, err := New(s.manifest)
	appMust(t, err)
	scratch, err := bolt.Open(filepath.Join(t.TempDir(), "control"), 0600, nil)
	appMust(t, err)
	c, err := s.replay(*g, s.tip.state.index, nil, scratch)
	appMust(t, scratch.Close())
	return c, err
}

type authorizationFault struct {
	name                 string
	height               int64
	signature, malformed int // Zero-based transaction indices, -1 to omit that fault.
	want                 error
}

// Rebuild both halves of each ABCI decision and the entire journal suffix.
// Only transaction bytes change. A signature-only change leaves all spend
// IDs and amounts intact, so an unchecked witness could otherwise pass.
func rewriteAuthorizationHistory(t *testing.T, app *Application, fault authorizationFault) {
	t.Helper()
	s := app.Store()
	appMust(t, s.db.Update(func(tx *bolt.Tx) error {
		j, err := journalFor(tx)
		if err != nil {
			return err
		}
		prev, err := j.read(fault.height - 1)
		if err != nil {
			return err
		}
		chain := utxo.Hash(prev[32:64])
		for h := fault.height; h <= s.tip.state.height; h++ {
			original, err := j.read(h)
			if err != nil {
				return err
			}
			row := bytes.Clone(original)
			b, err := decodeBlock(h, row[64:])
			if err != nil {
				return err
			}
			if h == fault.height {
				if fault.signature >= 0 {
					raw := b.Transactions[fault.signature]
					raw[len(raw)-1] ^= 1
				}
				if fault.malformed >= 0 {
					other := b.Transactions[fault.malformed]
					if bytes.HasPrefix(other, []byte(qclaims.Magic)) {
						other[len(qclaims.Magic)] ^= 1 // Keep the claim tag but change its network.
					} else {
						other[0] ^= 1
					}
				}
			}
			request, err := appRequest(app, b).Marshal()
			if err != nil {
				return err
			}
			chain = sealRecord(row, chain, utxo.Hash(original[:32]), h)
			key := heightKey(h)
			if j.byHeight {
				if err := j.DeleteBucket(key); err != nil {
					return err
				}
			}
			c := checkpoint{state: State{height: h}, row: row}
			if err := c.writeJournal(tx); err != nil {
				return err
			}
			if err := tx.Bucket(decisions).Put(key, fingerprint(digest("request", request), row)); err != nil {
				return err
			}
		}
		return nil
	}))

	// Check the persisted rows before testing execution. A stale request
	// digest or a framing failure must not account for the rejection.
	appMust(t, s.db.View(func(tx *bolt.Tx) error {
		scan, err := rowBufferScan(tx)
		if err != nil {
			return err
		}
		initial, err := scan.rows.read(0)
		if err != nil {
			return err
		}
		chain := utxo.Hash(initial[32:64])
		var through int64
		err = scan.walk(1, func(b Block, row []byte) error {
			if b.Height == fault.height && fault.height == 3 && fault.malformed >= 0 {
				claim := b.Transactions[fault.malformed]
				network := s.tip.state.network
				network[0] ^= 1
				if len(claim) != qclaims.WireSize || !bytes.HasPrefix(claim, []byte(qclaims.Magic)) ||
					!bytes.Equal(claim[len(qclaims.Magic):len(qclaims.Magic)+len(network)], network[:]) {
					t.Fatal("claim network change missing from stored history")
				}
			}
			raw, err := appRequest(app, b).Marshal()
			if err != nil {
				return err
			}
			root, err := checkedRoot(tx, b, digest("request", raw))
			if err != nil {
				return err
			}
			chain = journalChain(chain, root, b.Height, row[64:])
			if chain != utxo.Hash(row[32:64]) {
				return errStore
			}
			through = b.Height
			return nil
		})
		if err != nil {
			return err
		}
		if through != s.tip.state.height || chain == s.tip.chain {
			t.Fatal("incomplete or unchanged journal suffix")
		}
		return nil
	}))
}

func TestReplayAuthorizationHistory(t *testing.T) {
	for _, layout := range []struct {
		name string
		mode openMode
	}{{"plain", createResident}, {"packed", createPackedResident}, {"height", createHeightJournal}} {
		t.Run(layout.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "history")
			app := signedAuthorizationHistory(t, path, layout.mode)
			s := app.Store()
			want, err := serialAuthorizationReplay(t, s)
			appMust(t, err)
			checkResidentLayout(t, s, true)
			check := func(t *testing.T, db *Store) {
				t.Helper()
				got := db.tip
				if !db.ResidentIndex() || db.PackedJournal() != layout.mode.packed() || db.HeightJournal() != (layout.mode == createHeightJournal) ||
					got.root != want.root || got.chain != want.chain || !bytes.Equal(got.row, want.row) ||
					!bytes.Equal(got.diskRow(), want.diskRow()) || !bytes.Equal(got.state.header(), want.state.header()) {
					t.Fatal("published checkpoint differs from serial replay")
				}
				// The damaged copy deliberately has a different journal pin.
				// Its original records and published index must still agree.
				appMust(t, db.db.View(func(tx *bolt.Tx) error {
					root, err := got.state.index.Audit(tx)
					if err != nil || root != want.root {
						return errStore
					}
					return got.state.auditFull(tx)
				}))
			}
			check(t, s)
			stop := errors.New("stop after the second payment group")
			applied := 0
			s.hook = func(stage string) error {
				if stage != "replayed" {
					t.Fatalf("unexpected stage %q", stage)
				}
				applied++
				if applied == 2 {
					return stop
				}
				return nil
			}
			err = s.Audit()
			s.hook = nil
			if err != stop || applied != 2 {
				t.Fatalf("interrupted after %d groups: %v", applied, err)
			}
			check(t, s)
			appMust(t, s.Audit())

			for _, fault := range []authorizationFault{
				{"first witness", 1, 0, -1, utxo.ErrAuthorization},
				{"last witness", 2, 33, -1, utxo.ErrAuthorization},
				{"short group before malformed spend", 2, 0, 1, utxo.ErrAuthorization},
				{"second half before malformed spend", 2, 32, 33, utxo.ErrAuthorization},
				{"malformed spend before last witness", 2, 33, 32, utxo.ErrEncoding},
				{"bad spend before valid claim", 3, 31, -1, utxo.ErrAuthorization},
				{"last witness before malformed claim", 3, 31, 32, utxo.ErrAuthorization},
				{"wrong network after valid group", 3, -1, 32, utxo.ErrNetwork},
				{"claim after valid group", 3, 32, -1, utxo.ErrAuthorization},
			} {
				t.Run(fault.name, func(t *testing.T) {
					copyPath := filepath.Join(t.TempDir(), "damaged")
					// Store opens only its original inode. Supply a new output
					// file directly instead of routing it through that opener.
					dst, err := os.OpenFile(copyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
					appMust(t, err)
					err = s.db.View(func(tx *bolt.Tx) error {
						_, err := tx.WriteTo(dst)
						return err
					})
					appMust(t, errors.Join(err, dst.Close()))
					damaged := testApplication(t, copyPath)
					db := damaged.Store()
					check(t, db)
					rewriteAuthorizationHistory(t, damaged, fault)
					if _, err := serialAuthorizationReplay(t, db); err != fault.want {
						t.Fatalf("serial replay returned %v, want %v", err, fault.want)
					}
					through := int64(0)
					db.hook = func(stage string) error {
						if stage != "replayed" {
							t.Fatalf("unexpected stage %q", stage)
						}
						through++
						return nil
					}
					err = db.Audit()
					db.hook = nil
					if err != fault.want || through != fault.height-1 {
						t.Fatalf("resident replay completed %d groups: %v, want %v", through, err, fault.want)
					}
					check(t, db)
					appMust(t, damaged.Close())
					reject := func() {
						t.Helper()
						before, err := os.ReadFile(copyPath)
						appMust(t, err)
						got, err := OpenReplica(copyPath, ledgerManifest(t), utxo.Hash{})
						if got != nil {
							got.Close()
							t.Fatal("published a replica after failed replay")
						}
						if err != fault.want {
							t.Fatalf("reopen returned %v, want %v", err, fault.want)
						}
						after, err := os.ReadFile(copyPath)
						appMust(t, err)
						if !bytes.Equal(before, after) {
							t.Fatal("failed replay changed the stored replica")
						}
					}
					for range 2 {
						reject()
					}
					if fault.height == 1 {
						// Only after rejecting the fully linked history, make
						// the reader fail on the following decision as well.
						other, err := bolt.Open(copyPath, 0600, &bolt.Options{Timeout: time.Second})
						appMust(t, err)
						err = other.Update(func(tx *bolt.Tx) error {
							return tx.Bucket(decisions).Delete(heightKey(2))
						})
						appMust(t, other.Close())
						appMust(t, err)
						reject()
					}
				})
			}
			appMust(t, app.Close())
			for range 2 {
				reopened, err := OpenReplica(path, ledgerManifest(t), utxo.Hash{})
				appMust(t, err)
				checkResidentLayout(t, reopened, true)
				check(t, reopened)
				appMust(t, reopened.Audit())
				appMust(t, reopened.Close())
			}
		})
	}
}
