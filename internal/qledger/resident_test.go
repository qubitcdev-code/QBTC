package qledger

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

func residentFixture(t *testing.T, path string) *Store {
	t.Helper()
	s, err := CreateResident(path, ledgerManifest(t))
	appMust(t, err)
	t.Cleanup(func() { s.Close() })
	checkResidentLayout(t, s, true)
	return s
}

// Read the storage boundary directly, independently of layout detection.
func checkResidentLayout(t *testing.T, s *Store, resident bool) {
	t.Helper()
	state, root := s.Tip()
	if s.ResidentIndex() != resident || s.db.NoSync || state.index != nil {
		t.Fatal("unexpected layout, asynchronous writes or escaped index")
	}
	appMust(t, s.db.View(func(tx *bolt.Tx) error {
		meta := tx.Bucket([]byte("qnr2.tree.meta"))
		if meta == nil || !bytes.Equal(meta.Get([]byte("root")), root[:]) ||
			tx.Bucket([]byte("qnr2.tree.data")) == nil || tx.Bucket([]byte("qnr2.tree.nodes")) != nil {
			t.Fatal("unexpected durable tree")
		}
		paths := tx.Bucket([]byte("qnr2.tree.paths"))
		switch layout := string(meta.Get([]byte("layout"))); {
		case resident:
			if layout != "resident/1" || paths != nil {
				t.Fatal("resident store retained a disk node index")
			}
			if _, err := qtree.Root(tx); err == nil {
				t.Fatal("opened a resident tree without its index")
			}
		case layout != "paths/1" || paths == nil:
			t.Fatal("expected the default path layout")
		}
		return s.pinned(tx)
	}))
}

// Compare even spent ID markers and exact replay inputs. Normalized logical
// rows let us ignore page allocation, freelists and the derived node layout.
func committedRows(t *testing.T, s *Store) map[string]string {
	t.Helper()
	rows := make(map[string]string)
	appMust(t, s.db.View(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{journal, decisions, []byte("qnr2.tree.data")} {
			b := tx.Bucket(name)
			if b == nil && bytes.Equal(name, decisions) {
				continue
			}
			if b == nil {
				t.Fatal("missing bucket", string(name))
			}
			if err := b.ForEach(func(k, v []byte) error {
				if v == nil {
					return errStore
				}
				rows[string(name)+"\x00"+string(k)] = string(v)
				return nil
			}); err != nil {
				return err
			}
		}
		rows["root"] = string(tx.Bucket([]byte("qnr2.tree.meta")).Get([]byte("root")))
		return nil
	}))
	return rows
}

func compareResidentStore(t *testing.T, disk, resident *Store) {
	t.Helper()
	checkResidentLayout(t, disk, false)
	checkResidentLayout(t, resident, true)
	left, root := disk.Tip()
	right, actual := resident.Tip()
	if !bytes.Equal(left.header(), right.header()) || root != actual || left.Totals() != right.Totals() ||
		left.Counters() != right.Counters() || left.Live() != right.Live() ||
		!maps.Equal(committedRows(t, disk), committedRows(t, resident)) {
		t.Fatal("durable records, commitments or accounting differ")
	}
	for h := int64(0); h <= left.Height(); h++ {
		want, err := disk.HistoricalRoot(h)
		appMust(t, err)
		got, err := resident.HistoricalRoot(h)
		appMust(t, err)
		if got != want {
			t.Fatal("different historical root", h)
		}
	}
	want, err := disk.Balances()
	appMust(t, err)
	got, err := resident.Balances()
	appMust(t, err)
	if !maps.Equal(got, want) {
		t.Fatal("owner balances differ")
	}
	appMust(t, resident.Audit())
}

func TestResidentFreshOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "resident")
	m := ledgerManifest(t)
	if s, err := CreateResident(path, m[:4]); err == nil {
		s.Close()
		t.Fatal("accepted an incomplete manifest")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid genesis left a file")
	}
	first, other := residentFixture(t, path), residentFixture(t, filepath.Join(dir, "other"))
	appMust(t, other.db.View(func(tx *bolt.Tx) error {
		if err := first.pinned(tx); err == nil {
			t.Fatal("accepted a different database at the same root")
		}
		return nil
	}))
	diskPath, digestPath := filepath.Join(dir, "paths"), filepath.Join(dir, "digest")
	disk := openFixture(t, diskPath)
	compareResidentStore(t, disk, first)
	digestGenesis(t, digestPath)
	appMust(t, disk.Close())
	appMust(t, first.Close())
	empty := filepath.Join(dir, "empty")
	appMust(t, os.WriteFile(empty, nil, 0600))
	for _, name := range []string{path, diskPath, digestPath, empty} {
		before, err := os.ReadFile(name)
		appMust(t, err)
		if s, err := CreateResident(name, m); err == nil {
			s.Close()
			t.Fatal("replaced an existing file", name)
		}
		after, err := os.ReadFile(name)
		appMust(t, err)
		if !bytes.Equal(before, after) {
			t.Fatal("changed an existing file", name)
		}
	}
	wrong := bytes.Clone(m)
	wrong[4] ^= 1
	if s, err := Open(path, wrong); err == nil {
		s.Close()
		t.Fatal("reopened with a different network")
	}
	if openFixture(t, digestPath).ResidentIndex() {
		t.Fatal("changed the legacy layout")
	}
	compareResidentStore(t, openFixture(t, diskPath), openFixture(t, path))
}

func TestResidentStoreTransitions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "resident")
	disk, resident := openFixture(t, filepath.Join(dir, "paths")), residentFixture(t, path)
	mixed := prepareCut(t, disk)
	for i := range 2 {
		state, _ := resident.Tip()
		applyLedger(t, resident, ledgerBlock(state, state.at.Add(time.Duration(i)*time.Second)))
	}
	compareResidentStore(t, disk, resident)
	before, root := resident.Tip()
	grant := utxo.Outpoint{TxID: digest("grant", before.network[:], make([]byte, 4))}
	coin, err := resident.Lookup(grant)
	appMust(t, err)
	// The valid claim runs before a malformed spend. No reward counters,
	// partial writes or ID markers may escape this rejected candidate.
	bad := mixed
	altered := bytes.Clone(mixed.Transactions[1])
	altered[len(altered)-1] ^= 1
	bad.Transactions = [][]byte{mixed.Transactions[0], altered}
	rejectLedger(t, resident, bad)
	for _, cut := range []string{"executed", "staged"} {
		fault := errors.New("injected rollback")
		resident.hook = func(stage string) error {
			if resident.tip.root != root || resident.tip.state.height != before.height {
				t.Fatal("published a pending block")
			}
			if stage == cut {
				return fault
			}
			return nil
		}
		if _, err := resident.Apply(mixed); !errors.Is(err, fault) {
			t.Fatal("missed rollback cut", cut, err)
		}
		resident.hook = nil
		got, err := resident.Lookup(grant)
		appMust(t, err)
		if got != coin {
			t.Fatal("rejected spend changed coin")
		}
		compareResidentStore(t, disk, resident)
	}
	want := applyLedger(t, disk, mixed)
	applyLedger(t, resident, mixed)
	compareResidentStore(t, disk, resident)
	if want.Counters().Redeemed[0].String() != "10" || want.Totals().Burned.String() != "5" {
		t.Fatal("fixture did not cover claims and fees")
	}
	appMust(t, resident.Close())
	resident = openFixture(t, path)
	applyLedger(t, resident, mixed)
	if _, err := resident.Lookup(grant); !errors.Is(err, utxo.ErrInput) {
		t.Fatal("spent grant resurrected", err)
	}
	conflict := mixed
	conflict.Hash[0] ^= 1
	if _, err := resident.Apply(conflict); !errors.Is(err, utxo.ErrConflictingBlock) {
		t.Fatal("conflicting replay", err)
	}
	compareResidentStore(t, disk, resident)
	// Simulate a lost acknowledgement after the database transaction.
	next := ledgerBlock(want, want.at.Add(time.Second))
	fault := errors.New("lost durable acknowledgement")
	resident.hook = func(stage string) error {
		if stage == "committed" {
			return fault
		}
		return nil
	}
	if _, err := resident.Apply(next); !errors.Is(err, fault) {
		t.Fatal("missed uncertain publication", err)
	}
	if state, _ := resident.Tip(); state.height != want.height {
		t.Fatal("published an uncertain checkpoint")
	}
	if _, err := resident.Lookup(grant); !errors.Is(err, fault) {
		t.Fatal("used index after uncertain commit", err)
	}
	if _, err := resident.Balances(); !errors.Is(err, fault) {
		t.Fatal("reported balances after uncertain commit", err)
	}
	if _, err := resident.Apply(next); !errors.Is(err, fault) {
		t.Fatal("continued after uncertain commit", err)
	}
	appMust(t, resident.Close())
	resident = openFixture(t, path)
	applyLedger(t, disk, next)
	compareResidentStore(t, disk, resident)
}

func TestResidentStoreCrash(t *testing.T) {
	testStoreCrash(t, createResident)
}

func TestResidentRejectsCorruption(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.db")
	s := residentFixture(t, source)
	mixed := prepareCut(t, s)
	state := applyLedger(t, s, mixed)
	grant := utxo.Outpoint{TxID: digest("grant", state.network[:], le.AppendUint32(nil, 1))}
	if _, err := s.Lookup(grant); err != nil {
		t.Fatal("missing control grant", err)
	}
	appMust(t, s.Close())
	data, err := os.ReadFile(source)
	appMust(t, err)
	for _, field := range []string{"marker", "missing-marker", "paths", "nodes", "root", "records", "coin", "owner", "id", "extra-id", "old-journal", "tip-journal", "forged-row"} {
		t.Run(field, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mutated.db")
			appMust(t, os.WriteFile(path, data, 0600))
			db := openFixture(t, path)
			appMust(t, db.db.Update(func(tx *bolt.Tx) error {
				meta := tx.Bucket([]byte("qnr2.tree.meta"))
				records := tx.Bucket([]byte("qnr2.tree.data"))
				j := tx.Bucket(journal)
				switch field {
				case "marker":
					return meta.Put([]byte("layout"), []byte("resident/2"))
				case "missing-marker":
					return meta.Delete([]byte("layout"))
				case "paths", "nodes":
					_, err := tx.CreateBucket([]byte("qnr2.tree." + field))
					return err
				case "root":
					return meta.Put([]byte("root"), make([]byte, 32))
				case "records":
					return tx.DeleteBucket([]byte("qnr2.tree.data"))
				case "coin":
					return records.Delete(coinKey(grant))
				case "owner":
					key := coinKey(grant)
					v := bytes.Clone(records.Get(key))
					v[17] ^= 1 // Keep the amount and wire length intact.
					return records.Put(key, v)
				case "id":
					return records.Delete(idKey(digest("grant", state.network[:], make([]byte, 4))))
				case "extra-id":
					return records.Put(idKey(utxo.Hash{9}), []byte{1})
				case "old-journal":
					return j.Delete(heightKey(1))
				case "tip-journal":
					key := heightKey(3)
					row := bytes.Clone(j.Get(key))
					row[32] ^= 1
					return j.Put(key, row)
				case "forged-row":
					// A self-consistent row digest cannot authenticate a changed
					// transaction signature. Only full replay can reject it.
					key := heightKey(3)
					before := j.Get(heightKey(2))
					tip := j.Get(key)
					inputs := bytes.Clone(tip[64:])
					inputs[len(inputs)-1] ^= 1
					row, _ := record(utxo.Hash(before[32:64]), utxo.Hash(tip[:32]), 3, inputs)
					return j.Put(key, row)
				default:
					return errors.New("unknown mutation")
				}
			}))
			if err := db.Audit(); err == nil {
				t.Fatal("audit accepted damaged state")
			}
			if field != "old-journal" {
				if balances, err := db.Balances(); err == nil || balances != nil {
					t.Fatal("obtained balances using a damaged view")
				}
			}
			if field == "owner" || field == "coin" {
				if _, err := db.Lookup(grant); err == nil || errors.Is(err, utxo.ErrInput) {
					t.Fatal("bad record was reported as valid or absent", err)
				}
			}
			appMust(t, db.Close())
			if reopened, err := Open(path, ledgerManifest(t)); err == nil {
				reopened.Close()
				t.Fatal("cold recovery accepted damaged state")
			}
		})
	}
}
