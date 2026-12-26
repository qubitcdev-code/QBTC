package qledger

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	bolt "go.etcd.io/bbolt"
)

func openFixture(t *testing.T, path string) *Store {
	t.Helper()
	db, err := Open(path, ledgerManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// Earn at height two. Combine a claim, a transfer, new subsidy, fee credits
// and burns at height three so every ledger component crosses the cut.
func prepareCut(t *testing.T, db *Store) Block {
	t.Helper()
	s, _ := db.Tip()
	s = applyLedger(t, db, ledgerBlock(s, s.at))
	s = applyLedger(t, db, ledgerBlock(s, s.at.Add(time.Second)))
	p := utxo.Outpoint{TxID: digest("grant", s.network[:], make([]byte, 4))}
	c, err := db.Lookup(p)
	if err != nil {
		t.Fatal(err)
	}
	spend, _ := signLedger(t, s, p, c, 8)
	_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	claim, err := qclaims.Sign(sk, s.network, 0, utxo.Amount{}, utxo.AmountFromUint64(10))
	if err != nil {
		t.Fatal(err)
	}
	return ledgerBlock(s, s.at.Add(time.Second+17*time.Nanosecond), claim, spend)
}

func TestStoreCrash(t *testing.T) {
	testStoreCrash(t, openOrCreate)
}

func TestPackedStoreCrash(t *testing.T) {
	testStoreCrash(t, createPacked)
}

func TestPackedResidentStoreCrash(t *testing.T) {
	testStoreCrash(t, createPackedResident)
}

func TestHeightJournalStoreCrash(t *testing.T) {
	testStoreCrash(t, createHeightJournal)
}

func testStoreCrash(t *testing.T, mode openMode) {
	t.Helper()
	test := t.Name()
	if phase := os.Getenv("QNR2_TEST_KILL"); phase != "" {
		path := os.Getenv("QNR2_TEST_PATH")
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("expected a fresh database path")
		}
		var db *Store
		if mode == createHeightJournal {
			db = heightFixture(t, path)
		} else if mode.packed() {
			db = packedFixture(t, path, mode.resident())
		} else if mode.resident() {
			db = residentFixture(t, path)
		} else {
			db = openFixture(t, path)
		}
		b := prepareCut(t, db)
		db.hook = func(stage string) error {
			if phase == stage {
				if err := os.WriteFile(path+".phase", []byte(stage), 0600); err != nil {
					return err
				}
				if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
					return err
				}
				// A successful syscall can return before delivery. Keep Apply
				// at the selected boundary until the child actually dies.
				time.Sleep(time.Minute) // Longer than the parent's timeout.
				return errors.New("child survived SIGKILL")
			}
			return nil
		}
		_, err := db.Apply(b)
		if err == nil && phase == "replayed" {
			// Audit calls the same full-history recovery as Open. Kill the
			// child after it verifies the first of three committed rows.
			err = db.Audit()
		}
		t.Fatal("child survived crash cut", phase, err)
	}
	control := openFixture(t, filepath.Join(t.TempDir(), "control.db"))
	b := prepareCut(t, control)
	_, oldRoot := control.Tip()
	want := applyLedger(t, control, b)
	_, newRoot := control.Tip()
	phases := []string{"executed", "staged", "committed"}
	if mode.resident() {
		phases = append(phases, "replayed")
	}
	for _, phase := range phases {
		t.Run(phase, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crash.db")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+test+"$")
			cmd.Env = append(os.Environ(), "QNR2_TEST_PATH="+path, "QNR2_TEST_KILL="+phase)
			deadline, _ := ctx.Deadline()
			out, err := cmd.CombinedOutput()
			if !time.Now().Before(deadline) || ctx.Err() != nil {
				t.Fatalf("child missed crash deadline: %v %s", err, out)
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("expected SIGKILL: %v %s", err, out)
			}
			if got, err := os.ReadFile(path + ".phase"); err != nil || string(got) != phase {
				t.Fatal("missing crash marker", err)
			}
			db := openFixture(t, path)
			if db.ResidentIndex() != mode.resident() || db.PackedJournal() != mode.packed() || db.HeightJournal() != (mode == createHeightJournal) {
				t.Fatal("crash recovery changed the storage layout")
			}
			recovered, root := db.Tip()
			expected := oldRoot
			if phase == "committed" || phase == "replayed" {
				expected = newRoot
			}
			if root != expected {
				t.Fatalf("wrong recovered root %x", root)
			}
			for range 2 {
				got := applyLedger(t, db, b)
				_, root = db.Tip()
				if root != newRoot || !bytes.Equal(got.header(), want.header()) {
					t.Fatal("replay diverged from uninterrupted commit")
				}
			}
			conflict := b
			conflict.Hash[0] ^= 1
			rejectLedger(t, db, conflict)
			t.Logf("SIGKILL cut=%s recovered=%d final=%x burned=%s", phase, recovered.height, root, want.Totals().Burned)
		})
	}
}

func TestUncertainCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	db := openFixture(t, path)
	b := prepareCut(t, db)
	fault := errors.New("uncertain publication")
	db.hook = func(stage string) error {
		if stage == "committed" {
			return fault
		}
		return nil
	}
	if _, err := db.Apply(b); !errors.Is(err, fault) {
		t.Fatal(err)
	}
	db.hook = nil
	if _, err := db.Apply(b); !errors.Is(err, fault) {
		t.Fatal("continued after uncertain commit")
	}
	if _, err := db.Lookup(utxo.Outpoint{}); !errors.Is(err, fault) {
		t.Fatal("read after uncertain commit")
	}
	if err := db.Audit(); !errors.Is(err, fault) {
		t.Fatal("audited stale tip")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openFixture(t, path)
	s, root := reopened.Tip()
	if s.height != b.Height {
		t.Fatal("missing durable commit")
	}
	if got, err := reopened.Apply(b); err != nil || got != root {
		t.Fatal("duplicate failed after reopen", err)
	}
}

func TestReplayRejectsCorruptHistory(t *testing.T) {
	for _, field := range []string{"missing", "root", "chain", "block", "truncated", "trailing"} {
		t.Run(field, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.db")
			db := openFixture(t, path)
			b := prepareCut(t, db)
			applyLedger(t, db, b)
			err := db.db.Update(func(tx *bolt.Tx) error {
				records := tx.Bucket(journal)
				key := heightKey(2)
				raw := bytes.Clone(records.Get(key))
				switch field {
				case "missing":
					return records.Delete(key)
				case "root":
					raw[0] ^= 1
				case "chain":
					raw[32] ^= 1
				case "block":
					raw[64] ^= 1
				case "truncated":
					raw = raw[:65]
				case "trailing":
					raw = append(raw, 0)
				}
				return records.Put(key, raw)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Audit(); err == nil {
				t.Fatal("accepted damaged history")
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if other, err := Open(path, ledgerManifest(t)); err == nil {
				other.Close()
				t.Fatal("reopened damaged history")
			}
		})
	}
}

func TestPinnedJournalPayload(t *testing.T) {
	db := openFixture(t, filepath.Join(t.TempDir(), "mutated.db"))
	b := prepareCut(t, db)
	state := applyLedger(t, db, b)
	_, expected := db.Tip()
	err := db.db.Update(func(tx *bolt.Tx) error {
		records := tx.Bucket(journal)
		key := heightKey(b.Height)
		raw := bytes.Clone(records.Get(key))
		raw[64] ^= 1
		return records.Put(key, raw)
	})
	if err != nil {
		t.Fatal(err)
	}
	changed := b
	changed.Hash[0] ^= 1
	for _, request := range []Block{b, changed, ledgerBlock(state, state.at.Add(time.Second))} {
		if _, err := db.Apply(request); !errors.Is(err, errStore) {
			t.Fatal("journal payload not pinned", err)
		}
	}
	if _, root := db.Tip(); root != expected {
		t.Fatal("advanced after journal mutation")
	}
}
