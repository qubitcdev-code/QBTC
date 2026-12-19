package qledger

import (
	"bytes"
	"maps"
	"path/filepath"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

// Reproduce the digest-addressed genesis database written before the
// path layout. No seed call can select the new format for this control.
func digestGenesis(t *testing.T, path string) {
	t.Helper()
	genesis, err := New(ledgerManifest(t))
	appMust(t, err)
	db, err := bolt.Open(path, 0600, nil)
	appMust(t, err)
	defer db.Close()
	appMust(t, db.Update(func(tx *bolt.Tx) error {
		root, err := qtree.Apply(tx, genesis.changes)
		if err != nil {
			return err
		}
		j, err := tx.CreateBucket(journal)
		if err != nil {
			return err
		}
		row, _ := record(utxo.Hash{}, root, 0, genesis.network[:])
		return j.Put(heightKey(0), row)
	}))
}

func TestStorePreservesNodeLayout(t *testing.T) {
	dir := t.TempDir()
	old, current := filepath.Join(dir, "digest.db"), filepath.Join(dir, "paths.db")
	digestGenesis(t, old)
	a, b := openFixture(t, old), openFixture(t, current)
	check := func() {
		t.Helper()
		var proof []byte
		for i, s := range []*Store{a, b} {
			appMust(t, s.Audit())
			appMust(t, s.db.View(func(tx *bolt.Tx) error {
				if (tx.Bucket([]byte("qnr2.tree.nodes")) != nil) != (i == 0) || (tx.Bucket([]byte("qnr2.tree.paths")) != nil) != (i == 1) {
					t.Fatal("node layout changed on open or write")
				}
				header, path, err := qtree.Prove(tx, []byte("H"))
				if err != nil {
					return err
				}
				if i == 1 && !bytes.Equal(proof, path) {
					t.Fatal("different header proofs")
				}
				proof = path
				return qtree.Verify(s.tip.root, []byte("H"), header, path)
			}))
		}
		left, err := a.Balances()
		appMust(t, err)
		right, err := b.Balances()
		appMust(t, err)
		if a.tip.root != b.tip.root || !bytes.Equal(a.tip.row, b.tip.row) || !maps.Equal(left, right) {
			t.Fatal("different execution checkpoints")
		}
	}
	check()
	transfer := prepareCut(t, a)
	for range 2 {
		st, _ := b.Tip()
		at := st.at
		if st.height > 0 {
			at = at.Add(time.Second)
		}
		applyLedger(t, b, ledgerBlock(st, at))
	}
	check()
	for _, s := range []*Store{a, b} {
		applyLedger(t, s, transfer)
		appMust(t, s.Close())
	}
	a, b = openFixture(t, old), openFixture(t, current)
	check()
	for _, s := range []*Store{a, b} {
		applyLedger(t, s, transfer)
		st, _ := s.Tip()
		applyLedger(t, s, ledgerBlock(st, st.at.Add(time.Second)))
	}
	check()
}
