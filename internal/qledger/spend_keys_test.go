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

// These deterministic test owners all map to slot 23. The group wraps
// past the end of the array and has more valid keys than available slots.
func collidingSpends(t testing.TB, msg utxo.Hash) []utxo.Witness {
	t.Helper()
	seeds := []byte{14, 34, 89, 90, 99, 126}
	spends := make([]utxo.Witness, len(seeds))
	for i, seed := range seeds {
		spends[i] = spendFixture(t, seed, msg)
		if utxo.OwnerID(spends[i].PublicKey)[0]%32 != 23 {
			t.Fatal("fixture no longer collides")
		}
	}
	return spends
}

func TestSpendKeyGroup(t *testing.T) {
	var keys spendKeys
	msg := utxo.Hash{3}
	spends := collidingSpends(t, msg)
	snapshot := func() (entries [32]*spendKey) {
		for i := range keys {
			entries[i] = keys[i].Load()
		}
		return entries
	}
	verify := func(w *utxo.Witness) bool {
		return keys.verify(utxo.OwnerID(w.PublicKey), msg, w)
	}
	var expected [32]*spendKey
	for i, slot := range []int{23, 31, 7, 15} {
		if !verify(&spends[i]) {
			t.Fatal("rejected colliding spend", i)
		}
		expected[slot] = keys[slot].Load()
		if expected[slot] == nil || expected[slot].packed != spends[i].PublicKey || snapshot() != expected {
			t.Fatal("unexpected insertion", i)
		}
	}
	for range 3 {
		for i := range 4 {
			w := &spends[i]
			if !verify(w) || snapshot() != expected {
				t.Fatal("did not reuse a decoded key", i)
			}
			next := &spends[(i+1)%4]
			owner := utxo.OwnerID(w.PublicKey)
			crossed := *w
			crossed.Signature = next.Signature
			if verify(&crossed) || keys.verify(owner, utxo.Hash{7}, w) ||
				keys.verify(owner, msg, next) || snapshot() != expected {
				t.Fatal("accepted an invalid hit or changed the group", i)
			}
		}
	}
	for i := 4; i < len(spends); i++ {
		bad := spends[i]
		bad.Signature[0] ^= 1
		if verify(&bad) || snapshot() != expected {
			t.Fatal("failed verification evicted a valid key", i)
		}
		if !verify(&spends[i]) {
			t.Fatal("full group rejected a new key", i)
		}
		expected[23] = keys[23].Load()
		if expected[23] == nil || expected[23].packed != spends[i].PublicKey || snapshot() != expected {
			t.Fatal("replacement changed another slot", i)
		}
	}
}

func TestConcurrentSpendKeyCollision(t *testing.T) {
	var keys spendKeys
	msg := utxo.Hash{6}
	spends := collidingSpends(t, msg)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 12 {
				w := &spends[(i+j)%len(spends)]
				owner := utxo.OwnerID(w.PublicKey)
				if !keys.verify(owner, msg, w) {
					t.Error("collision rejected a valid signature")
					return
				}
				crossed := *w
				crossed.Signature = spends[(i+j+1)%len(spends)].Signature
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

// Keep the original direct mapping only as a benchmark control.
func verifyDirectSlot(keys *spendKeys, owner, message utxo.Hash, w *utxo.Witness) bool {
	if utxo.OwnerID(w.PublicKey) != owner {
		return false
	}
	slot := &keys[int(owner[0])%len(keys)]
	entry := slot.Load()
	miss := entry == nil || entry.packed != w.PublicKey
	if miss {
		entry = &spendKey{packed: w.PublicKey}
		entry.key.Unpack(&entry.packed)
	}
	if !mldsa65.Verify(&entry.key, message[:], []byte(spendContext), w.Signature[:]) {
		return false
	}
	if miss {
		slot.Store(entry)
	}
	return true
}

// Each operation verifies one signature. Both implementations start warm
// and cycle over exactly the same signed spends in the same order.
func BenchmarkSpendKeySlots(b *testing.B) {
	msg := utxo.Hash{4}
	same := collidingSpends(b, msg)
	distinct := []utxo.Witness{spendFixture(b, 5, msg), spendFixture(b, 26, msg), spendFixture(b, 40, msg), same[0]}
	pair := []utxo.Witness{distinct[0], distinct[1], distinct[2], spendFixture(b, 9, msg)}
	for i, slot := range []byte{30, 25, 12, 23} {
		if utxo.OwnerID(distinct[i].PublicKey)[0]%32 != slot {
			b.Fatal("distinct-slot fixture changed", i)
		}
	}
	if utxo.OwnerID(pair[3].PublicKey)[0]%32 != 30 {
		b.Fatal("expected exactly one pair sharing slot 30")
	}
	for _, tc := range []struct {
		name    string
		spends  []utxo.Witness
		prefill []utxo.Witness
	}{
		{"single", distinct[:1], nil},
		{"distinct", distinct, nil},
		{"one-pair", pair, nil},
		{"same-slot", same[:4], nil},
		{"overflow", same, nil},
		// Both new owners replace the same home slot. Four ways do
		// not eliminate misses when a full group changes working set.
		{"full-then-pair", same[4:], same[:4]},
	} {
		owners := make([]utxo.Hash, len(tc.spends))
		for i := range tc.spends {
			owners[i] = utxo.OwnerID(tc.spends[i].PublicKey)
		}
		for _, impl := range []struct {
			name   string
			verify func(*spendKeys, utxo.Hash, utxo.Hash, *utxo.Witness) bool
		}{
			{"direct", verifyDirectSlot},
			{"four-way", (*spendKeys).verify},
		} {
			b.Run(tc.name+"/"+impl.name, func(b *testing.B) {
				var keys spendKeys
				for i := range tc.prefill {
					w := &tc.prefill[i]
					if !impl.verify(&keys, utxo.OwnerID(w.PublicKey), msg, w) {
						b.Fatal("prefill failed")
					}
				}
				for i := range tc.spends {
					if !impl.verify(&keys, owners[i], msg, &tc.spends[i]) {
						b.Fatal("warm-up failed")
					}
				}
				b.ReportAllocs()
				i := 0
				for b.Loop() {
					if !impl.verify(&keys, owners[i], msg, &tc.spends[i]) {
						b.Fatal("valid spend rejected")
					}
					i = (i + 1) % len(tc.spends)
				}
			})
		}
	}
}
