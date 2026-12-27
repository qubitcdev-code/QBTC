package qledger

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	bolt "go.etcd.io/bbolt"
)

func TestRowBufferFraming(t *testing.T) {
	original := bytes.Repeat([]byte{0x23}, 8192)
	n := len(original)
	literal := testEnvelope(rowLiteral, n, original)
	var slot []byte
	checkLiteral := func() {
		t.Helper()
		row, err := unpackRowInto(literal, &slot)
		appMust(t, err)
		if &row[0] != &literal[rowHeader] || !bytes.Equal(row, original) {
			t.Fatal("lost borrowed literal")
		}
	}
	checkLiteral()
	if slot != nil {
		t.Fatal("retained a borrowed literal")
	}
	var peak int
	var first *byte
	for _, size := range []int{n, maxSnapshotRow, 4096} {
		raw := bytes.Repeat([]byte{byte(size / 4096)}, size)
		wire, err := packRow(raw)
		appMust(t, err)
		before := bytes.Clone(wire)
		row, err := unpackRowInto(wire, &slot)
		appMust(t, err)
		if wire[0] != rowS2 || !bytes.Equal(row, raw) || !bytes.Equal(wire, before) ||
			cap(slot) != max(peak, size) || cap(row) != len(row) || (size <= peak) != (first == &row[0]) {
			t.Fatalf("incorrect storage or decode at size %d", size)
		}
		first = &row[0]
		peak = max(peak, size)
		checkLiteral()
	}
}

// Keep literals below the S2 threshold but above a quarter of a 4 KiB
// page. A by-height bucket then stores them out of line. Opening an
// unaligned inline bucket twice can return two distinct bbolt copies.
var rowBufferSizes = []int{8192, 16384, 6144, 5120, 1400, 9200, 7232, 1600, 9216, 8192}

// Exercise the actual bbolt cursor and decision fingerprint checks. These
// synthetic transaction bytes are for scanning only, never for execution.
func rowBufferFixture(t *testing.T, name []byte, broken int64) (*bolt.DB, [][]byte) {
	t.Helper()
	db, err := bolt.Open(filepath.Join(t.TempDir(), "rows.db"), 0600, &bolt.Options{PageSize: 4096})
	appMust(t, err)
	t.Cleanup(func() { appMust(t, db.Close()) })
	want := [][]byte{make([]byte, 96)}
	appMust(t, db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucket(name)
		appMust(t, err)
		d, err := tx.CreateBucket(decisions)
		appMust(t, err)
		appMust(t, b.Put(heightKey(0), want[0]))
		appMust(t, d.Put(heightKey(0), want[0][:32]))
		j, err := journalFor(tx)
		appMust(t, err)
		for i, n := range rowBufferSizes {
			h := int64(i + 1)
			block := Block{Height: h, Hash: utxo.Hash{byte(h)}, Transactions: [][]byte{bytes.Repeat([]byte{byte(h)}, n)}}
			if h > 1 {
				block.Votes = make([]issuance.Vote, 4)
			}
			row, err := encodeBlockRow(block)
			appMust(t, err)
			row[0] = byte(h)
			want = append(want, row)
			wire := row
			if j.packed {
				wire, err = packRow(row)
				appMust(t, err)
				if (wire[0] == rowLiteral) != (n < 4096) {
					t.Fatalf("wrong fixture encoding at %d", h)
				}
				if h == broken {
					wire = testEnvelope(rowS2, len(row), wire[rowHeader:len(wire)-5])
				}
			}
			appMust(t, j.appendRow(h, wire))
			appMust(t, d.Put(heightKey(h), fingerprint(block.Hash, row)))
		}
		return nil
	}))
	return db, want
}

func rowBufferScan(tx *bolt.Tx) (replayScan, error) {
	j, err := journalFor(tx)
	if err != nil {
		return replayScan{}, err
	}
	c := j.Cursor()
	_, initial := c.First()
	d, err := decisionCursor(tx, initial, true)
	return replayScan{rows: j, journal: c, decisions: d}, err
}

func TestRowBufferHandoff(t *testing.T) {
	for _, name := range [][]byte{journal, packedJournal, heightJournal} {
		t.Run(string(name), func(t *testing.T) {
			db, want := rowBufferFixture(t, name, 0)
			synctest.Test(t, func(t *testing.T) {
				appMust(t, db.View(func(tx *bolt.Tx) error {
					scan, err := rowBufferScan(tx)
					appMust(t, err)
					wires := make([][]byte, len(want))
					for i := 1; i < len(want); i++ {
						key := heightKey(int64(i))
						wires[i], err = scan.rows.raw(key, scan.rows.Get(key))
						appMust(t, err)
					}
					var slots [2]*byte
					var capacity [2]int
					var last []byte
					seen := 0
					owned, err := scan.readAhead(1, utxo.Hash{}, func(b Block, row []byte, _ utxo.Hash) error {
						seen++
						// The next row has been decoded but cannot be handed off.
						synctest.Wait()
						if int(b.Height) != seen || !bytes.Equal(row, want[seen]) || len(b.Transactions) != 1 ||
							!bytes.Equal(b.Transactions[0], bytes.Repeat([]byte{byte(seen)}, rowBufferSizes[seen-1])) {
							t.Fatalf("overwritten or out of order at %d", seen)
						}
						wire := wires[seen]
						switch {
						case !scan.rows.packed:
							if &row[0] != &wire[0] {
								t.Fatal("copied plain row")
							}
						case wire[0] == rowLiteral:
							if &row[0] != &wire[rowHeader] {
								t.Fatal("copied literal")
							}
						default:
							i := seen & 1
							if slots[1-i] == &row[0] || (len(row) <= capacity[i]) != (slots[i] == &row[0]) {
								t.Fatalf("wrong slot at %d", seen)
							}
							slots[i] = &row[0]
							capacity[i] = max(capacity[i], len(row))
						}
						last = row
						return nil
					})
					appMust(t, err)
					if seen != len(want)-1 || !bytes.Equal(owned, want[seen]) || &last[0] == &owned[0] {
						t.Fatal("missing or borrowed final row")
					}
					scan.journal.Last()
					empty, err := scan.readAhead(int64(len(want)), utxo.Hash{}, func(Block, []byte, utxo.Hash) error {
						return errStore
					})
					if err != nil || empty != nil {
						t.Fatal("empty suffix returned a row or an error", err)
					}

					// Ordinary walks still return independent S2 rows.
					serial, err := rowBufferScan(tx)
					appMust(t, err)
					var retained [][]byte
					appMust(t, serial.walk(1, func(_ Block, row []byte) error {
						retained = append(retained, row)
						return nil
					}))
					if len(retained) != seen {
						t.Fatal("short serial walk")
					}
					for i, row := range retained {
						if !bytes.Equal(row, want[i+1]) {
							t.Fatalf("serial row %d changed", i+1)
						}
					}
					return nil
				}))
			})
		})
	}
}

func TestRowBufferEarlyStop(t *testing.T) {
	for _, broken := range []int64{0, 4} {
		db, want := rowBufferFixture(t, heightJournal, broken)
		synctest.Test(t, func(t *testing.T) {
			appMust(t, db.View(func(tx *bolt.Tx) error {
				stop := errors.New("execution failed")
				for _, interrupt := range []bool{true, false} {
					scan, err := rowBufferScan(tx)
					appMust(t, err)
					seen := 0
					owned, err := scan.readAhead(1, utxo.Hash{}, func(b Block, row []byte, _ utxo.Hash) error {
						seen++
						if b.Height == 3 {
							synctest.Wait()
							if !bytes.Equal(row, want[3]) {
								t.Fatal("prefetch damaged current row")
							}
							if interrupt {
								return stop
							}
						}
						return nil
					})
					switch {
					case err != nil && owned != nil:
						t.Fatal("failed scan returned a checkpoint")
					case interrupt:
						if err != stop || seen != 3 {
							t.Fatalf("lost earlier error: %v at %d", err, seen)
						}
					case broken != 0:
						if !errors.Is(err, errStore) || seen != 3 {
							t.Fatalf("lost framing error: %v at %d", err, seen)
						}
					case err != nil || seen != len(want)-1:
						t.Fatalf("failed after interruption: %v at %d", err, seen)
					}
				}
				return nil
			}))
		})
	}
}

func TestRowBufferConcurrentReaders(t *testing.T) {
	db, want := rowBufferFixture(t, packedJournal, 0)
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var held [2][]byte
		var errs [2]error
		var seen [2]int
		for i := range 2 {
			go func() {
				errs[i] = db.View(func(tx *bolt.Tx) error {
					scan, err := rowBufferScan(tx)
					if err != nil {
						return err
					}
					_, err = scan.readAhead(1, utxo.Hash{}, func(b Block, row []byte, _ utxo.Hash) error {
						seen[i]++
						if b.Height == 1 {
							held[i] = row
							<-release
						}
						if int(b.Height) != seen[i] || !bytes.Equal(row, want[seen[i]]) {
							return errStore
						}
						return nil
					})
					return err
				})
			}()
		}
		// Both consumers hold row one while their readers prepare row two.
		synctest.Wait()
		if !bytes.Equal(held[0], want[1]) || !bytes.Equal(held[1], want[1]) || &held[0][0] == &held[1][0] {
			t.Error("overlapping readers did not get independent rows")
		}
		close(release)
		synctest.Wait()
		for i, err := range errs {
			if err != nil || seen[i] != len(want)-1 {
				t.Fatalf("reader %d stopped at %d: %v", i, seen[i], err)
			}
		}
	})
}
