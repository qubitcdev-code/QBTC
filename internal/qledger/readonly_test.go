package qledger

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

func TestStateReadOnlyRouting(t *testing.T) {
	for _, layout := range []string{"resident", "paths", "digest"} {
		t.Run(layout, func(t *testing.T) {
			db, err := bolt.Open(filepath.Join(t.TempDir(), "state"), 0600, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var s State
			if s.reader(nil) != nil {
				t.Fatal("genesis must use only its overlay")
			}
			if err := db.Update(func(tx *bolt.Tx) error {
				var err error
				switch layout {
				case "resident":
					s.index, err = qtree.InitResident(tx)
				case "paths":
					err = qtree.InitPaths(tx)
				}
				if err != nil {
					return err
				}
				_, err = s.index.Apply(tx, map[string][]byte{"coin": {1}})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			key := []byte("coin")
			check := func(read recordReader, want byte) {
				t.Helper()
				got, err := read(key)
				if err != nil || !bytes.Equal(got, []byte{want}) {
					t.Fatalf("got %x, %v, want %d", got, err, want)
				}
			}
			var prior recordReader
			if err := db.View(func(tx *bolt.Tx) error {
				prior = s.reader(tx)
				check(prior, 1)
				s.changes = map[string][]byte{"coin": nil}
				if got, err := s.overlay(prior, key); got != nil || err != nil {
					t.Fatal("overlay deletion ignored")
				}
				s.changes = nil
				check(prior, 1)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Update(func(tx *bolt.Tx) error {
				read := s.reader(tx)
				check(read, 1)
				if _, err := s.index.Apply(tx, map[string][]byte{"coin": {2}}); err != nil {
					return err
				}
				if s.index != nil {
					if _, err := read(key); err == nil {
						t.Fatal("accepted a staged resident update")
					}
				} else {
					check(read, 2)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.View(func(tx *bolt.Tx) error {
				if _, err := prior(key); err == nil {
					t.Fatal("accepted a closed transaction")
				}
				check(s.reader(tx), 2)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
