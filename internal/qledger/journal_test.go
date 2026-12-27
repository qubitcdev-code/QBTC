package qledger

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func testEnvelope(method byte, size int, payload []byte) []byte {
	b := binary.BigEndian.AppendUint32([]byte{method}, uint32(size))
	b = append(b, payload...)
	return binary.BigEndian.AppendUint32(b, crc32.Checksum(b, crc32.MakeTable(crc32.Castagnoli)))
}

func TestPackedRowBoundaries(t *testing.T) {
	for _, n := range []int{0, 63, maxSnapshotRow + 1} {
		if out, err := packRow(make([]byte, n)); err == nil || out != nil {
			t.Fatal("invalid row size accepted", n)
		}
	}
	rng := rand.New(rand.NewSource(241))
	for _, n := range []int{64, 96, 4095, 4096, maxSnapshotRow} {
		for _, random := range []bool{true, false} {
			raw := make([]byte, n)
			if random {
				_, _ = rng.Read(raw)
			}
			packed, err := packRow(raw)
			appMust(t, err)
			if (packed[0] == rowLiteral) != (random || n < 4096) || len(packed) > n+rowOverhead {
				t.Fatal("unexpected compression or expansion", n, random)
			}
			decoded, err := unpackRow(packed)
			appMust(t, err)
			if !bytes.Equal(decoded, raw) {
				t.Fatal("lossy journal row")
			}
		}
	}
}

func TestPackedRowStrictFraming(t *testing.T) {
	row := bytes.Repeat([]byte{42}, 8192)
	n := len(row)
	data, err := packRow(row)
	appMust(t, err)
	if data[0] != rowS2 {
		t.Fatal("expected a compressed row")
	}
	const crc = 4
	payload := data[rowHeader : len(data)-crc : len(data)-crc]
	// 8192 encoded with a redundant continuation byte.
	overlong := append([]byte{0x80, 0xc0, 0x00}, payload[2:]...)
	invalid := [][]byte{
		nil, data[:rowOverhead], make([]byte, maxSnapshotRow+rowOverhead+1),
		testEnvelope(1, n, payload),
		testEnvelope(rowLiteral, n, payload),
		testEnvelope(rowS2, n, row),
		testEnvelope(rowS2, n-1, payload),
		testEnvelope(rowS2, n+1, payload),
		testEnvelope(rowS2, 63, payload),
		testEnvelope(rowS2, maxSnapshotRow+1, payload),
		testEnvelope(rowS2, n, overlong),
		testEnvelope(rowS2, n, binary.AppendUvarint(nil, 1<<32-1)),
		testEnvelope(rowS2, n, append(payload, 0)),
		testEnvelope(rowS2, n, append(payload, payload...)),
	}
	for i := range payload {
		invalid = append(invalid, testEnvelope(rowS2, n, payload[:i]))
	}
	for i := range data {
		bad := bytes.Clone(data)
		bad[i] ^= 1
		invalid = append(invalid, bad)
	}
	bad := bytes.Clone(payload)
	bad[0] = 0
	invalid = append(invalid, testEnvelope(rowS2, n, bad))
	var slot []byte
	if _, err := unpackRowInto(data, &slot); err != nil || cap(slot) < n {
		t.Fatalf("could not prepare a decode buffer: %v", err)
	}
	first := &slot[:1][0]
	for i, wire := range invalid {
		if decoded, err := unpackRow(wire); !errors.Is(err, errStore) || decoded != nil {
			t.Fatal("invalid envelope accepted", i)
		}
		var empty []byte
		if decoded, err := unpackRowInto(wire, &empty); !errors.Is(err, errStore) || decoded != nil || empty != nil {
			t.Fatal("invalid row accepted or retained in an empty slot", i)
		}
		if decoded, err := unpackRowInto(wire, &slot); !errors.Is(err, errStore) || decoded != nil ||
			cap(slot) < n || &slot[:1][0] != first {
			t.Fatal("invalid row accepted or replaced the existing slot", i)
		}
	}
	if decoded, err := unpackRowInto(data, &slot); err != nil || !bytes.Equal(decoded, row) {
		t.Fatal("decode failed after malformed input", err)
	}
}

func packedFixture(t *testing.T, path string, resident bool) *Store {
	t.Helper()
	s, err := CreatePacked(path, ledgerManifest(t), resident)
	appMust(t, err)
	t.Cleanup(func() { s.Close() })
	checkResidentLayout(t, s, resident)
	if !s.PackedJournal() {
		t.Fatal("missing packed journal")
	}
	return s
}

func TestPackedJournalProfiles(t *testing.T) {
	m := ledgerManifest(t)
	for _, kind := range []string{"reopen", "missing", "both", "unknown", "snapshot", "broken entry", "wrong payload"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test.db")
			s := packedFixture(t, path, false)
			b := prepareCut(t, s)
			applyLedger(t, s, b)
			if kind == "reopen" {
				if err := s.db.View(func(tx *bolt.Tx) error {
					if tx.Bucket(journal) != nil || tx.Bucket(packedJournal) == nil {
						t.Fatal("unexpected bucket layout")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				appMust(t, s.Close())
				if _, err := CreatePacked(path, m, true); !errors.Is(err, os.ErrExist) {
					t.Fatal("replaced existing database", err)
				}
				s = openFixture(t, path)
				if !s.PackedJournal() || s.ResidentIndex() {
					t.Fatal("layout changed")
				}
				return
			}
			appMust(t, s.db.Update(func(tx *bolt.Tx) error {
				switch kind {
				case "missing":
					return tx.DeleteBucket(packedJournal)
				case "both":
					_, err := tx.CreateBucket(journal)
					return err
				case "unknown":
					_, err := tx.CreateBucket([]byte("QNR2/journal/4"))
					return err
				case "snapshot":
					_, err := tx.CreateBucket(snapshotBucket)
					return err
				case "broken entry":
					return tx.Bucket(packedJournal).Put(heightKey(1), []byte{42})
				default:
					// Even an envelope with a valid checksum must replay.
					entry := bytes.Clone(s.tip.row)
					entry[32] ^= 1
					return tx.Bucket(packedJournal).Put(heightKey(b.Height), testEnvelope(rowLiteral, len(entry), entry))
				}
			}))
			if s.Audit() == nil {
				t.Fatal("audited a damaged journal")
			}
			appMust(t, s.Close())
			if db, err := Open(path, m); err == nil {
				db.Close()
				t.Fatal("reopened invalid storage")
			}
		})
	}
}

// Keep the number of signatures fixed and vary only the number of keys.
// Generate real witnesses once, outside the codec measurements.
func BenchmarkPackedJournal(b *testing.B) {
	network := digest("fixture", []byte("journal"))
	for _, owners := range []int{1, 4, utxo.MaxBlockInputs} {
		block := Block{Height: 1, Hash: digest("fixture", network[:])}
		for i := range utxo.MaxBlockInputs {
			pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{byte(i%owners + 1)})
			var pub [mldsa65.PublicKeySize]byte
			pk.Pack(&pub)
			input := utxo.Outpoint{TxID: digest("grant", network[:], le.AppendUint32(nil, uint32(i)))}
			coin := Coin{Owner: utxo.OwnerID(pub), Value: utxo.AmountFromUint64(100), First: 1}
			raw, err := SignOne(sk, network, input, coin, coin.Owner, utxo.AmountFromUint64(1))
			if err != nil {
				b.Fatal(err)
			}
			block.Transactions = append(block.Transactions, raw)
		}
		data, err := encodeBlock(block)
		if err != nil {
			b.Fatal(err)
		}
		row, _ := record(utxo.Hash{}, utxo.Hash{}, block.Height, data)
		packed, err := packRow(row)
		if err != nil {
			b.Fatal(err)
		}
		decoded, err := unpackRow(packed)
		if err != nil || !bytes.Equal(decoded, row) {
			b.Fatal("journal round trip failed", err)
		}
		for _, method := range []string{"encode", "decode"} {
			b.Run(fmt.Sprintf("keys=%d/%s", owners, method), func(b *testing.B) {
				b.SetBytes(int64(len(row)))
				for b.Loop() {
					var err error
					if method == "encode" {
						_, err = packRow(row)
					} else {
						_, err = unpackRow(packed)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(len(row)), "canonical-B")
				b.ReportMetric(float64(len(packed)), "stored-B")
			})
		}
	}
}
