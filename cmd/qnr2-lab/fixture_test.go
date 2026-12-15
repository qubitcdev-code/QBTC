package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func scheduleKeys() [][]byte {
	var keys [][]byte
	for i := byte(11); i < 15; i++ {
		pub, _ := mldsa65.NewKeyFromSeed(&[32]byte{i})
		var key [mldsa65.PublicKeySize]byte
		pub.Pack(&key)
		keys = append(keys, key[:])
	}
	return keys
}

func TestFixtureKeyBinding(t *testing.T) {
	keys := scheduleKeys()
	_, payout := fixturePayout(0)
	var packed [mldsa65.PublicKeySize]byte
	payout.Public().(*mldsa65.PublicKey).Pack(&packed)
	for _, bad := range [][][]byte{nil, keys[:3], append(keys, keys[0]), {keys[0], keys[1], keys[2], keys[0]}, {nil, keys[1], keys[2], keys[3]}, {keys[0], keys[1], keys[2], packed[:]}} {
		if _, err := manifest(bad); err == nil {
			t.Fatal("accepted invalid validator keys")
		}
	}
	m, err := manifest(keys)
	if err != nil {
		t.Fatal(err)
	}
	n := sha256.Sum256(bytes.Join(keys, nil))
	if !bytes.Equal(m[4:36], n[:]) {
		t.Fatal("nonce")
	}
	db, err := qledger.Open(filepath.Join(t.TempDir(), "fixture.db"), m)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	keys[1], keys[2] = keys[2], keys[1]
	if _, err := block(keys, db); err == nil {
		t.Fatal("accepted reordered generators")
	}
}

func TestSchedule(t *testing.T) {
	keys := scheduleKeys()
	// Exercise both cases where the claimant signed or missed heights 3..5.
	sortIndex := 0
	for i, key := range keys {
		a, b := sha256.Sum256(key), sha256.Sum256(keys[sortIndex])
		if bytes.Compare(a[:20], b[:20]) < 0 {
			sortIndex = i
		}
	}
	keys[0], keys[sortIndex] = keys[sortIndex], keys[0]
	for _, offline := range []bool{false, true} {
		if offline {
			keys[0], keys[3] = keys[3], keys[0]
		}
		m, err := manifest(keys)
		if err != nil {
			t.Fatal(err)
		}
		db, err := qledger.Open(filepath.Join(t.TempDir(), "fixture.db"), m)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var rewards, fees [4]uint64
		missing := sha256.Sum256(keys[3])
		a := utxo.AmountFromUint64
		for h := 1; h <= 8; h++ {
			b, err := block(keys, db)
			if err != nil {
				t.Fatal(h, err)
			}
			again, err := block(keys, db)
			if err != nil || !reflect.DeepEqual(b, again) {
				t.Fatal("non-deterministic block", h, err)
			}
			offset := []int64{0, 0, 1, 2, 3, 3155673599, 3155673600, 3155673601, 3155673602}[h]
			if b.Height != int64(h) || !b.Time.Equal(time.Unix(951782400+offset, 0)) || len(b.Transactions) != []int{0, 1, 0, 1, 1, 0, 0, 1, 1}[h] {
				t.Fatal("schedule mismatch", h, b.Time)
			}
			if (h == 1 && len(b.Votes) != 0) || (h > 1 && len(b.Votes) != 4) {
				t.Fatal("vote count", h)
			}
			for i, v := range b.Votes {
				if h >= 4 && h <= 6 && bytes.Equal(v.Address[:], missing[:20]) {
					if v.Flag != types.BlockIDFlagAbsent {
						t.Fatal("absent vote", h, i)
					}
					continue
				}
				if v.Flag != types.BlockIDFlagCommit {
					t.Fatal("commit vote", h, i)
				}
				switch h {
				case 2, 3, 4:
					rewards[i] += 475334331155161
				case 5:
					rewards[i] += 4753343311551612
				}
				if h == 4 {
					fees[i]++
				}
				if h == 7 {
					fees[i] += 2
				}
			}
			root, err := db.Apply(b)
			if err != nil {
				t.Fatal(h, err)
			}
			s, _ := db.Tip()
			gross := uint64(1000)
			for i := range rewards {
				gross += rewards[i]
				if s.Totals().Rewards[i] != a(rewards[i]) || s.Counters().Fees[i] != a(fees[i]) {
					t.Fatal("incorrect slot", h, i)
				}
			}
			live := []uint64{1000, 992, 992, 1091, 1076, 1076, 1076, 1060, 959 + rewards[0] + fees[0]}[h]
			burn := []uint64{0, 8, 8, 9, 21, 21, 21, 29, 30}[h]
			redeemed := []uint64{0, 0, 0, 100, 100, 100, 100, 100, rewards[0] + fees[0]}[h]
			if s.Live() != a(live) || s.Totals().Gross != a(gross) || s.Totals().Burned != a(burn) || s.Counters().Redeemed != [4]utxo.Amount{a(redeemed)} {
				t.Fatal("balance mismatch", h, s.Live(), s.Totals(), s.Counters())
			}
			if h == 8 {
				want := "83608d1f23852d4fc0986b55968c68f7c4e9ecbaf8a620c026c86b0487c328c7"
				if offline {
					want = "78c5dabcdffd019f397df372d8626ce1bc4512ea68ab96825465d94a8efc0c04"
				}
				if hex.EncodeToString(root[:]) != want {
					t.Fatalf("final root %x", root)
				}
			}
		}
		if _, err := block(keys, db); err == nil {
			t.Fatal("accepted height nine")
		}
		if err := db.Audit(); err != nil {
			t.Fatal(err)
		}
	}
}
