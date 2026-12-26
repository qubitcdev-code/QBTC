package qledger

import (
	"sync/atomic"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

// Expansion derives a matrix from the public key. Share immutable
// expansions across repeated spends, never the result of Verify.
type spendKey struct {
	packed [mldsa65.PublicKeySize]byte
	key    mldsa65.PublicKey
}

type spendKeys [32]atomic.Pointer[spendKey]

var decodedSpenders spendKeys

func (keys *spendKeys) verify(owner, message utxo.Hash, w *utxo.Witness) bool {
	if utxo.OwnerID(w.PublicKey) != owner {
		return false
	}
	// Probe the original slot first, then the other three in its group.
	// Slots never become empty. Fill the first vacancy, or replace the
	// original slot if the whole group is occupied.
	const ways = 4
	home := int(owner[0]) % len(keys)
	slot := &keys[home]
	entry := slot.Load()
	hit := entry != nil && entry.packed == w.PublicKey
	if !hit && entry != nil {
		for way := 1; way < ways; way++ {
			next := &keys[(home+way*(len(keys)/ways))%len(keys)]
			other := next.Load()
			if other == nil || other.packed == w.PublicKey {
				slot, entry, hit = next, other, other != nil
				break
			}
		}
	}
	previous := entry
	if !hit {
		entry = &spendKey{packed: w.PublicKey}
		entry.key.Unpack(&entry.packed)
	}
	if !mldsa65.Verify(&entry.key, message[:], []byte(spendContext), w.Signature[:]) {
		return false
	}
	if !hit {
		// A racing replacement only loses this cache insertion.
		slot.CompareAndSwap(previous, entry)
	}
	return true
}
