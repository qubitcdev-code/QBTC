package qledger

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

// Exercise working coins, spent IDs, a dependent same-block transfer, a
// missing vote, a claim, its lock, an empty block and the mature spend.
func recoveryHistory(t *testing.T, path string, packed bool) *Application {
	t.Helper()
	app := recoveryHistoryWithFee(t, path, packed, 8)
	state, _ := app.Store().Tip()
	a := utxo.AmountFromUint64
	if state.Live() != a(78) || state.Totals().Burned != a(22) ||
		state.Counters().Fees != [4]utxo.Amount{a(3), a(3), a(3), a(2)} || state.Counters().Redeemed[0] != a(10) {
		t.Fatal("unexpected monetary fixture")
	}
	return app
}

func recoveryHistoryWithFee(t *testing.T, path string, packed bool, finalFee uint64) *Application {
	t.Helper()
	if packed {
		appMust(t, packedFixture(t, path, true).Close())
	} else {
		appMust(t, residentFixture(t, path).Close())
	}
	return commitRecoveryHistory(t, path, finalFee)
}

func heightRecoveryHistory(t *testing.T, path string) *Application {
	t.Helper()
	appMust(t, heightFixture(t, path).Close())
	return commitRecoveryHistory(t, path, 8)
}

func commitRecoveryHistory(t *testing.T, path string, finalFee uint64) *Application {
	t.Helper()
	app := testApplication(t, path)
	_, init := appProfile(t)
	_, err := app.InitChain(t.Context(), init)
	appMust(t, err)
	store := app.Store()
	state, _ := store.Tip()
	step := func(txs ...[]byte) {
		block := ledgerBlock(state, init.Time.Add(time.Duration(state.height)*time.Second), txs...)
		if block.Height == 2 {
			block.Votes[3].Flag = types.BlockIDFlagAbsent
		}
		if block.Height == 5 {
			block.Hash = digest("fixture", txs[0])
		}
		req := appRequest(app, block)
		_, err := app.FinalizeBlock(t.Context(), req)
		appMust(t, err)
		_, err = app.Commit(t.Context(), nil)
		appMust(t, err)
		state, _ = store.Tip()
	}
	a := utxo.AmountFromUint64
	owner := state.validators[0].Owner
	grant := utxo.Outpoint{TxID: digest("grant", state.network[:], make([]byte, 4))}
	first, p := signLedger(t, state, grant, Coin{a(100), owner, 1}, 8)
	step(first)
	second, q := signLedger(t, state, p, Coin{a(92), owner, 1}, 4)
	third, r := signLedger(t, state, q, Coin{a(88), owner, 2}, 4)
	step(second, third)
	_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	claim, err := qclaims.Sign(sk, state.network, 0, a(0), a(10))
	appMust(t, err)
	fourth, _ := signLedger(t, state, r, Coin{a(84), owner, 2}, 8)
	step(claim, fourth)
	step()
	point := utxo.Outpoint{TxID: digest("claim-id", claim[:69])}
	spend, _ := signLedger(t, state, point, Coin{a(9), owner, 4}, finalFee)
	step(spend)
	return app
}

func TestResidentRecoveryDifferential(t *testing.T) {
	for name, packed := range map[string]bool{"plain": false, "packed": true} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "store")
			a := recoveryHistory(t, path, packed)
			s := a.Store()
			balances, err := s.Balances()
			appMust(t, err)
			g, err := New(s.manifest)
			appMust(t, err)
			scratch, err := bolt.Open(filepath.Join(dir, "control.db"), 0600, &bolt.Options{NoSync: true})
			appMust(t, err)
			defer scratch.Close()
			want, err := s.replay(*g, s.tip.state.index, nil, scratch)
			appMust(t, err)
			if _, err := s.replay(*g, nil, nil, nil); err == nil {
				t.Fatal("allowed a disk profile without scratch storage")
			}
			if _, err := s.replay(*g, s.tip.state.index, &snapshotExport{}, nil); err == nil {
				t.Fatal("allowed an export without scratch storage")
			}
			pinned := &Store{db: s.db, pin: utxo.Hash{1}}
			if _, err := pinned.replay(*g, s.tip.state.index, nil, nil); !errors.Is(err, errStore) {
				t.Fatal("allowed pinned recovery without scratch storage")
			}
			appMust(t, a.Close())
			missing := filepath.Join(dir, "no-scratch")
			for _, name := range []string{"TMPDIR", "TEMP", "TMP"} {
				t.Setenv(name, missing)
			}
			for range 2 {
				reopened, err := OpenReplica(path, ledgerManifest(t), utxo.Hash{})
				appMust(t, err)
				got := reopened.tip
				if !reopened.ResidentIndex() || reopened.PackedJournal() != packed ||
					got.root != want.root || got.chain != want.chain || !bytes.Equal(got.row, want.row) ||
					!bytes.Equal(got.diskRow(), want.diskRow()) || !bytes.Equal(got.state.header(), want.state.header()) {
					t.Fatal("checkpoint differs from scratch database replay")
				}
				appMust(t, reopened.db.View(func(tx *bolt.Tx) error {
					j, err := journalFor(tx)
					if err != nil {
						return err
					}
					raw := j.Get(heightKey(got.state.height))
					v, err := j.decode(raw)
					if err != nil {
						return err
					}
					if &got.diskRow()[0] == &raw[0] || &got.row[0] == &v[0] {
						t.Fatal("recovered checkpoint aliases the database mapping")
					}
					return nil
				}))
				actual, err := reopened.Balances()
				appMust(t, err)
				if !maps.Equal(balances, actual) {
					t.Fatal("recovery changed balances")
				}
				appMust(t, reopened.Audit())
				appMust(t, reopened.Close())
			}
			if _, err := os.Stat(missing); !os.IsNotExist(err) {
				t.Fatal("created a scratch directory")
			}
		})
	}
}

// Preserve framing and decision fingerprints in every case. Recompute
// the entire suffix except when testing a single interior chain digest.
func corruptRecoveryHistory(t *testing.T, s *Store, height int64, kind string) {
	t.Helper()
	appMust(t, s.db.Update(func(tx *bolt.Tx) error {
		j, err := journalFor(tx)
		if err != nil {
			return err
		}
		idx := tx.Bucket(decisions)
		rewrite := func(h int64, row []byte) error {
			key := heightKey(h)
			if j.byHeight {
				// writeJournal creates a fresh child for each height.
				if err := j.DeleteBucket(key); err != nil {
					return err
				}
			}
			c := checkpoint{state: State{height: h}, row: row}
			if err := c.writeJournal(tx); err != nil {
				return err
			}
			return idx.Put(key, fingerprint(utxo.Hash(idx.Get(key)[:32]), row))
		}
		prev, err := j.read(height - 1)
		if err != nil {
			return err
		}
		chain := utxo.Hash(prev[32:64])
		for h := height; h <= s.tip.state.height; h++ {
			raw, err := j.read(h)
			if err != nil {
				return err
			}
			if kind == "chain" {
				// Keep the root, execution input and every later row intact.
				row := bytes.Clone(raw)
				row[32] ^= 1
				if err := rewrite(h, row); err != nil {
					return err
				}
				decoded, err := j.read(h)
				if err != nil || !bytes.Equal(decoded, row) {
					return errStore
				}
				cursor := idx.Cursor()
				cursor.Seek(heightKey(h - 1))
				return nextDecision(cursor, heightKey(h), decoded)
			}
			root := utxo.Hash(raw[:32])
			data := bytes.Clone(raw[64:])
			if h == height {
				b, err := decodeBlock(h, data)
				if err != nil {
					return err
				}
				switch kind {
				case "root":
					root[0] ^= 1
				case "duplicate":
					b.Transactions[1] = b.Transactions[0]
				default:
					first := b.Transactions[0]
					first[len(first)-1] ^= 1
				}
				data, err = encodeBlock(b)
				if err != nil {
					return err
				}
			}
			row, next := record(chain, root, h, data)
			chain = next
			if err := rewrite(h, row); err != nil {
				return err
			}
		}
		return nil
	}))
}

func requireRecoveryFailure(t *testing.T, app *Application, path string, want error) {
	t.Helper()
	if err := app.Store().Audit(); !errors.Is(err, want) {
		t.Fatalf("audit returned %v, want %v", err, want)
	}
	appMust(t, app.Close())
	replica, err := OpenReplica(path, ledgerManifest(t), utxo.Hash{})
	if replica != nil || !errors.Is(err, want) {
		t.Fatalf("unexpected recovery result %v, want %v", err, want)
	}
}

func TestResidentRecoveryCorruption(t *testing.T) {
	for name, packed := range map[string]bool{"plain": false, "packed": true} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				kind   string
				height int64
				want   error
			}{
				{"first spend", 1, utxo.ErrAuthorization},
				{"middle spend", 2, utxo.ErrAuthorization},
				{"claim", 3, utxo.ErrAuthorization},
				{"last spend", 5, utxo.ErrAuthorization},
				{"duplicate", 2, utxo.ErrEncoding},
				{"root", 4, errStore},
				{"chain", 2, errStore},
			} {
				t.Run(tc.kind, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "store")
					a := recoveryHistory(t, path, packed)
					corruptRecoveryHistory(t, a.Store(), tc.height, tc.kind)
					requireRecoveryFailure(t, a, path, tc.want)
				})
			}
		})
	}
}

// Substitute the complete committed record set of a second valid history
// at the same height. Its own root and monetary invariants must pass. Only
// the unchanged journal and decisions identify which history belongs here.
func TestResidentRecoveryRejectsDifferentValidTree(t *testing.T) {
	for name, packed := range map[string]bool{"plain": false, "packed": true} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "original")
			app := recoveryHistory(t, path, packed)
			other := recoveryHistoryWithFee(t, filepath.Join(dir, "other"), packed, 4)
			s, alt := app.Store(), other.Store()
			appMust(t, s.Audit())
			appMust(t, alt.Audit())
			state, root := s.Tip()
			replacement, want := alt.Tip()
			if state.Height() != replacement.Height() || state.NetworkID() != replacement.NetworkID() ||
				root == want || state.Live() == replacement.Live() {
				t.Fatal("expected distinct valid histories at the same height")
			}

			changes := make(map[string][]byte)
			appMust(t, s.db.View(func(tx *bolt.Tx) error {
				return s.tip.state.index.Walk(tx, func(k, _ []byte) error {
					changes[string(k)] = nil
					return nil
				})
			}))
			appMust(t, alt.db.View(func(tx *bolt.Tx) error {
				return alt.tip.state.index.Walk(tx, func(k, v []byte) error {
					changes[string(k)] = bytes.Clone(v)
					return nil
				})
			}))
			appMust(t, other.Close())
			appMust(t, s.db.Update(func(tx *bolt.Tx) error {
				got, err := s.tip.state.index.Apply(tx, changes)
				if err != nil || got != want {
					return errStore
				}
				return nil
			}))
			appMust(t, s.db.View(func(tx *bolt.Tx) error {
				index, err := qtree.LoadResident(tx)
				if err != nil || index == nil {
					return errStore
				}
				got, err := index.Audit(tx)
				if err != nil || got != want {
					return errStore
				}
				replacement.index = index
				return replacement.auditFull(tx)
			}))
			requireRecoveryFailure(t, app, path, errStore)
		})
	}
}

func TestResidentReadAheadInterruption(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode openMode
		cut  int
	}{
		{"plain", createResident, 1},
		{"packed", createPackedResident, 1},
		// The empty fourth block borrows a literal row from its child bucket.
		{"height", createHeightJournal, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store")
			var a *Application
			if tc.mode == createHeightJournal {
				a = heightRecoveryHistory(t, path)
			} else {
				a = recoveryHistory(t, path, tc.mode.packed())
			}
			s := a.Store()
			before := s.tip
			if tc.mode == createHeightJournal {
				appMust(t, s.db.View(func(tx *bolt.Tx) error {
					j, err := journalFor(tx)
					if err != nil {
						return err
					}
					key := heightKey(int64(tc.cut + 1))
					raw, err := j.raw(key, j.Get(key))
					if err != nil {
						return err
					}
					row, err := j.decode(raw)
					if err != nil || raw[0] != rowLiteral || &row[0] != &raw[rowHeader] {
						t.Fatal("expected a literal row borrowed from the next height bucket")
					}
					return nil
				}))
			}
			synctest.Test(t, func(t *testing.T) {
				stop := errors.New("interrupted replay")
				panicOnCut := false
				applied := 0
				s.hook = func(stage string) error {
					if stage != "replayed" {
						t.Fatalf("unexpected cut %q", stage)
					}
					applied++
					if applied < tc.cut {
						return nil
					}
					// The reader must stop at the next handoff. Leaving
					// a blocked reader behind would deadlock this test.
					synctest.Wait()
					if panicOnCut {
						panic(stop)
					}
					return stop
				}
				defer func() { s.hook = nil }()
				if err := s.Audit(); !errors.Is(err, stop) || applied != tc.cut {
					t.Fatalf("replayed %d rows, error %v", applied, err)
				}
				// Panicking while the next row is waiting must also join
				// the reader before the read transaction releases its pages.
				applied, panicOnCut = 0, true
				defer func() {
					if got := recover(); got != stop || applied != tc.cut {
						t.Fatalf("replayed %d rows, panic %v", applied, got)
					}
				}()
				_ = s.Audit()
			})
			appMust(t, s.Audit())
			appMust(t, a.Close())
			replica, err := OpenReplica(path, ledgerManifest(t), utxo.Hash{})
			appMust(t, err)
			defer replica.Close()
			checkResidentLayout(t, replica, true)
			if replica.PackedJournal() != tc.mode.packed() ||
				replica.HeightJournal() != (tc.mode == createHeightJournal) {
				t.Fatal("interrupted read-ahead changed the storage profile")
			}
			if got := replica.tip; got.root != before.root || got.chain != before.chain ||
				!bytes.Equal(got.row, before.row) || !bytes.Equal(got.diskRow(), before.diskRow()) ||
				!bytes.Equal(got.state.header(), before.state.header()) {
				t.Fatal("interrupted read-ahead changed the checkpoint")
			}
		})
	}
}

func TestResidentReadAheadMalformedBucket(t *testing.T) {
	t.Run("earlier invalid spend", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "store")
		a := heightRecoveryHistory(t, path)
		s := a.Store()
		corruptRecoveryHistory(t, s, 1, "first spend")
		appMust(t, s.db.Update(func(tx *bolt.Tx) error {
			child := tx.Bucket(heightJournal).Bucket(heightKey(2))
			return child.Put([]byte("extra"), []byte{1})
		}))
		requireRecoveryFailure(t, a, path, utxo.ErrAuthorization)
	})
	t.Run("invalid suffix", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "store")
		a := heightRecoveryHistory(t, path)
		s := a.Store()
		appMust(t, s.Audit())
		appMust(t, s.db.Update(func(tx *bolt.Tx) error {
			// Leave all valid rows and decisions intact. A nested bucket
			// in place of the next row must not end replay successfully.
			child, err := tx.Bucket(heightJournal).CreateBucket(heightKey(s.tip.state.height + 1))
			if err != nil {
				return err
			}
			_, err = child.CreateBucket(heightRow)
			return err
		}))
		// Check the scan itself, since the packed tip check would also
		// reject a surplus height if the reader swallowed its error.
		appMust(t, s.db.View(func(tx *bolt.Tx) error {
			j, err := journalFor(tx)
			if err != nil {
				return err
			}
			scan := replayScan{rows: j, journal: j.Cursor()}
			scan.journal.First()
			var through int64
			last, err := scan.readAhead(1, utxo.Hash{}, func(b Block, _ []byte, _ utxo.Hash) error {
				through = b.Height
				return nil
			})
			if last != nil || through != s.tip.state.height || !errors.Is(err, errStore) {
				t.Fatalf("read through height %d, scan error %v", through, err)
			}
			return nil
		}))
		requireRecoveryFailure(t, a, path, errStore)
		if db, err := Open(path, ledgerManifest(t)); db != nil || !errors.Is(err, errStore) {
			t.Fatalf("unexpected open result for malformed suffix: %v", err)
		}
	})
}

func TestResidentReadAheadDecisionOrder(t *testing.T) {
	for name, packed := range map[string]bool{"plain": false, "packed": true} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name           string
				earlier, extra bool
				want           error
			}{
				{"missing", false, false, errStore},
				{"surplus", false, true, errStore},
				{"earlier execution error", true, false, utxo.ErrAuthorization},
			} {
				t.Run(tc.name, func(t *testing.T) {
					path := filepath.Join(t.TempDir(), "store")
					a := recoveryHistory(t, path, packed)
					s := a.Store()
					if tc.earlier {
						corruptRecoveryHistory(t, s, 1, "first spend")
					}
					appMust(t, s.db.Update(func(tx *bolt.Tx) error {
						idx := tx.Bucket(decisions)
						if tc.extra {
							return idx.Put(heightKey(s.tip.state.height+1), make([]byte, 64))
						}
						return idx.Delete(heightKey(2))
					}))
					requireRecoveryFailure(t, a, path, tc.want)
				})
			}
		})
	}
}

// A malformed suffix without a matching decision leaves a complete
// original history. Only the scan error can keep that prefix from passing.
func TestResidentReadAheadInvalidSuffix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		packed bool
		size   int
	}{
		{"short plain", false, 1},
		{"short packed", true, 1},
		{"mapped plain", false, 2 * os.Getpagesize()},
		{"mapped packed", true, 2 * os.Getpagesize()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store")
			a := recoveryHistory(t, path, tc.packed)
			s := a.Store()
			appMust(t, s.db.Update(func(tx *bolt.Tx) error {
				j, err := journalFor(tx)
				if err != nil {
					return err
				}
				return j.Put(heightKey(s.tip.state.height+1), bytes.Repeat([]byte{42}, tc.size))
			}))
			requireRecoveryFailure(t, a, path, errStore)
		})
	}
}
