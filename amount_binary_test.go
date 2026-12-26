package utxo_test

import (
	"encoding/binary"
	"errors"
	"math/big"
	"math/rand/v2"
	"slices"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
)

func TestAtomicBytesLE(t *testing.T) {
	check := func(raw [16]byte) {
		t.Helper()
		be := raw
		slices.Reverse(be[:])
		want, wantErr := utxo.ParseAmount(new(big.Int).SetBytes(be[:]).String())
		got, err := utxo.AmountFromAtomicBytesLE(raw)
		if !errors.Is(err, wantErr) || got != want {
			t.Fatalf("%x decoded as %v, %v, want %v, %v", raw, got, err, want, wantErr)
		}
		if err == nil && got.AtomicBytesLE() != raw {
			t.Fatalf("noncanonical amount %x", raw)
		}
	}
	for i := 0; i < 128; i++ {
		var raw [16]byte
		raw[i/8] = 1 << (i % 8)
		check(raw)
	}
	max, ok := new(big.Int).SetString("92233720368547758070000000000", 10)
	if !ok || max.String() != utxo.MaxAmount().String() {
		t.Fatal("unexpected amount limit")
	}
	for offset := -1; offset <= 1; offset++ {
		v := new(big.Int).Add(max, big.NewInt(int64(offset)))
		var raw [16]byte
		v.FillBytes(raw[:])
		slices.Reverse(raw[:])
		check(raw)
	}
	check([16]byte{})
	rng := rand.New(rand.NewPCG(43, 9))
	for range 1024 {
		var raw [16]byte
		binary.LittleEndian.PutUint64(raw[:8], rng.Uint64())
		binary.LittleEndian.PutUint64(raw[8:], rng.Uint64()>>31)
		check(raw)
	}
}
