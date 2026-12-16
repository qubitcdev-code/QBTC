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
	// A slot is only a hint. A collision forces a full decode.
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
