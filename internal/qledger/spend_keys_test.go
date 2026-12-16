package qledger

import (
	"sync"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

func spendFixture(t testing.TB, seed byte, msg utxo.Hash) utxo.Witness {
	t.Helper()
	pub, priv := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{seed})
	var w utxo.Witness
	pub.Pack(&w.PublicKey)
	if err := mldsa65.SignTo(priv, msg[:], []byte(spendContext), false, w.Signature[:]); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestDecodedSpendersCheckEverySignature(t *testing.T) {
	var keys spendKeys
	msg := utxo.Hash{1}
	w := spendFixture(t, 1, msg)
	owner := utxo.OwnerID(w.PublicKey)
	slot := &keys[int(owner[0])%len(keys)]
	bad := w
	bad.Signature[0] ^= 1
	if keys.verify(owner, msg, &bad) || slot.Load() != nil {
		t.Fatal("failed verification populated a slot")
	}
	if !keys.verify(owner, msg, &w) {
		t.Fatal("rejected valid signature")
	}
	original := slot.Load()
	if !keys.verify(owner, msg, &w) || original == nil || original != slot.Load() {
		t.Fatal("expected a reused public key")
	}
	if keys.verify(owner, msg, &bad) || keys.verify(owner, utxo.Hash{2}, &w) ||
		keys.verify(utxo.Hash{}, msg, &w) {
		t.Fatal("accepted a modified spend")
	}
	w.PublicKey[0] ^= 1
	if original.packed == w.PublicKey || keys.verify(owner, msg, &w) {
		t.Fatal("borrowed or accepted a modified public key")
	}
}

func TestConcurrentSpendKeyCollision(t *testing.T) {
	var keys spendKeys
	msg := utxo.Hash{6}
	var bySlot [len(keys)]*utxo.Witness
	var pair [2]*utxo.Witness
	for i := range len(keys) + 1 {
		w := spendFixture(t, byte(i), msg)
		slot := int(utxo.OwnerID(w.PublicKey)[0]) % len(keys)
		if prev := bySlot[slot]; prev != nil {
			pair = [2]*utxo.Witness{prev, &w}
			break
		}
		bySlot[slot] = &w
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 12 {
				w := pair[(i+j)%2]
				owner := utxo.OwnerID(w.PublicKey)
				if !keys.verify(owner, msg, w) {
					t.Error("collision rejected a valid signature")
					return
				}
				crossed := *w
				crossed.Signature = pair[(i+j+1)%2].Signature
				if keys.verify(owner, msg, &crossed) {
					t.Error("another key's signature accepted")
					return
				}
			}
		}()
	}
	wg.Wait()
}

func BenchmarkSpendKeys(b *testing.B) {
	var keys spendKeys
	msg := utxo.Hash{4}
	w := spendFixture(b, 3, msg)
	owner := utxo.OwnerID(w.PublicKey)
	b.Run("unpack-every-time", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var pk mldsa65.PublicKey
			pk.Unpack(&w.PublicKey)
			if utxo.OwnerID(w.PublicKey) != owner ||
				!mldsa65.Verify(&pk, msg[:], []byte(spendContext), w.Signature[:]) {
				b.Fatal("rejected signature")
			}
		}
	})
	b.Run("repeated-public-key", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !keys.verify(owner, msg, &w) {
				b.Fatal("rejected signature")
			}
		}
	})
}
