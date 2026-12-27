package qledger

import (
	"bytes"
	"path/filepath"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func TestRowBufferComputedChain(t *testing.T) {
	for _, name := range [][]byte{journal, packedJournal, heightJournal} {
		t.Run(string(name), func(t *testing.T) {
			db, want := rowBufferFixture(t, name, 0)
			appMust(t, db.View(func(tx *bolt.Tx) error {
				scan, err := rowBufferScan(tx)
				appMust(t, err)
				parent := utxo.Hash{17, 23}
				h := int64(1)
				// Every fixture row has valid framing and a matching decision.
				// No stored link is correct. Examine the scanner alone to
				// ensure that the following link still uses its computed parent.
				_, err = scan.readAhead(1, parent, func(b Block, v []byte, got utxo.Hash) error {
					if b.Height != h || h >= int64(len(want)) || !bytes.Equal(v, want[h]) {
						t.Fatalf("wrong journal data at %d", h)
					}
					_, next := record(parent, utxo.Hash(want[h][:32]), h, want[h][64:])
					if got != next || bytes.Equal(got[:], v[32:64]) {
						t.Fatalf("computed chain mismatch at %d", h)
					}
					parent = next
					h++
					return nil
				})
				appMust(t, err)
				if h != int64(len(want)) {
					t.Fatalf("incomplete scan at %d", h)
				}
				return nil
			}))
		})
	}
}

func TestRowBufferHeightRejectsForgedSuffix(t *testing.T) {
	for _, kind := range []string{"chain", "root"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger")
			app := heightRecoveryHistory(t, path)
			corruptRecoveryHistory(t, app.Store(), 2, kind)
			requireRecoveryFailure(t, app, path, errStore)
		})
	}
}

// A valid decision can bind a bad authorization and a bad chain on the
// very same row. Execution errors must win even if the reader has already
// computed that row's link.
func TestRowBufferAuthorizationBeforeJournalLink(t *testing.T) {
	for _, layout := range []string{"plain", "packed", "height"} {
		t.Run(layout, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger")
			var app *Application
			if layout == "height" {
				app = heightRecoveryHistory(t, path)
			} else {
				app = recoveryHistory(t, path, layout == "packed")
			}
			corruptRecoveryHistory(t, app.Store(), 1, "first spend")
			corruptRecoveryHistory(t, app.Store(), 1, "chain")
			requireRecoveryFailure(t, app, path, utxo.ErrAuthorization)
		})
	}
}
