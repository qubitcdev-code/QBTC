package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"testing"

	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func TestBenchGrantEncoding(t *testing.T) {
	le := binary.LittleEndian
	owner := utxo.Hash{1, 2, 3}
	const total = 100 * utxo.AtomicUnitsPerQBTC
	// Divide independently using two 64-bit limbs.
	for _, count := range []int{1, 2, 3, 5, 6, 100, 4095, 4096} {
		hi, carry := bits.Div64(0, total>>64, uint64(count))
		lo, rem := bits.Div64(carry, total&(1<<64-1), uint64(count))
		raw := appendMiningGrants(nil, owner, count)
		if len(raw) != 4+count*57 || int(le.Uint32(raw)) != count {
			t.Fatal("grant count", count)
		}
		for i := range count {
			if i == count-1 {
				lo, carry = bits.Add64(lo, rem, 0)
				hi += carry
			}
			b := raw[4+i*57:]
			if b[0] != byte(issuance.Mining) || le.Uint64(b[1:]) != lo || le.Uint64(b[9:]) != hi || utxo.Hash(b[17:]) != owner || le.Uint64(b[49:]) != 1 {
				t.Fatalf("bad grant %d of %d", i, count)
			}
		}
	}
}

func TestBenchCLI(t *testing.T) {
	for _, count := range []int{1, 3} {
		root := filepath.Join(t.TempDir(), "homes")
		args := []string{"init", "--experimental", "--root", root}
		if count != 1 {
			args = append(args, "--bench-grants", fmt.Sprint(count))
		}
		if err := run(context.Background(), args); err != nil {
			t.Fatal(err)
		}
		manifest, err := os.ReadFile(filepath.Join(root, "coordinator", "manifest.bin"))
		if err != nil {
			t.Fatal(err)
		}
		const offset = 44 + validators*(ml.PubKeySize+8+32)
		s, err := qledger.New(manifest)
		if err != nil {
			t.Fatal(err)
		}
		owner := s.Validators()[0].Owner
		if !bytes.Equal(manifest[offset:], appendMiningGrants(nil, owner, count)) {
			t.Fatal("unexpected grant list")
		}
		if s.Totals().Gross.QBTCString() != "100" || s.Totals().Issued[issuance.Mining] != s.Totals().Gross || s.Live() != s.Totals().Gross {
			t.Fatal("inconsistent genesis budget")
		}
		network := s.NetworkID()
		for node := 0; node <= validators; node++ {
			db, err := qledger.Open(filepath.Join(root, fmt.Sprintf("node%d", node), "data", "qnr2.db"), manifest)
			if err != nil {
				t.Fatal(err)
			}
			for i := range count {
				preimage := append([]byte("QBTC/QNR2/grant\x00"), network[:]...)
				id := sha256.Sum256(binary.LittleEndian.AppendUint32(preimage, uint32(i)))
				c, err := db.Lookup(utxo.Outpoint{TxID: id})
				expected := "100000000000000000000"
				if count == 3 {
					expected = "33333333333333333333"
					if i == 2 {
						expected = "33333333333333333334"
					}
				}
				if err != nil || c.Owner != owner || c.Value.String() != expected || c.First != 1 {
					db.Close()
					t.Fatalf("node %d grant %d: %v, %v", node, i, c, err)
				}
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRejectBenchGrantCounts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "invalid")
	for _, n := range []string{"0", "-1", "4097", "abc", "1.2"} {
		if err := run(context.Background(), []string{"init", "--experimental", "--root", root, "--bench-grants", n}); err == nil {
			t.Fatal("accepted count", n)
		}
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			t.Fatal("invalid init created a home")
		}
	}
}
