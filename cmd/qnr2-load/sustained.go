package main

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

const (
	sustainedRate  = 110
	sustainedLanes = 1024
	highRate       = 220
	highLanes      = 2048
	twoHours       = 7200
)

// Both the live and offline callers must explicitly select the same
// profile. An incomplete long run cannot satisfy a shorter grant count.
func (r *replay) selectSustained(seconds string, target ...string) bool {
	rate, lanes := sustainedRate, sustainedLanes
	if len(target) > 0 {
		if len(target) != 1 || target[0] != "200" || seconds == "7200" {
			return false
		}
		rate, lanes = highRate, highLanes
	}
	if r.grants != lanes {
		return false
	}
	switch seconds {
	case "30":
		r.sustainedSeconds = 30
	case "300":
		r.sustainedSeconds = 300
	case "1800":
		r.sustainedSeconds = 1800
	case "7200":
		r.sustainedSeconds = twoHours
	default:
		return false
	}
	r.offerRate = rate
	return true
}

// Require an external manifest pin before two-hour or high-rate replay.
// The coordinator keeps this digest outside the driver's writable mount.
func (r *replay) selectVerification(args []string, manifest []byte) bool {
	if len(args) == 0 {
		return false
	}
	if len(args) == 1 && args[0] != "7200" {
		return r.selectSustained(args[0])
	}
	pin := sha256.Sum256(manifest)
	if args[len(args)-1] != hex.EncodeToString(pin[:]) {
		return false
	}
	if args[0] == "7200" {
		return len(args) == 2 && r.selectSustained(args[0])
	}
	return len(args) == 3 && r.selectSustained(args[0], args[1])
}

func (r *replay) complete() bool {
	if r.grants <= 1 {
		return r.transfers > 0 && r.claims > 0
	}
	count := r.grants
	if r.sustainedSeconds != 0 {
		count = r.sustainedSeconds * r.offerRate
	}
	return r.claims == 0 && r.transfers == count
}

// follow is called after checking the signed successor of the parent and
// before applying that successor. Lookup supplies the exact signed coin,
// including the height at which the preceding transfer created it.
func (w *workload) follow(db *qledger.Store, parent []byte, next, lanes int) ([]byte, receipt, error) {
	const witness = mldsa65.PublicKeySize + mldsa65.SignatureSize
	if len(parent) <= witness || (lanes != sustainedLanes && lanes != highLanes) || next < lanes {
		return nil, receipt{}, mismatch
	}
	body := parent[:len(parent)-witness]
	p := utxo.Outpoint{TxID: sha256.Sum256(append([]byte("QBTC/QNR2/tx\x00"), body...))}
	coin, err := db.Lookup(p)
	if err != nil {
		return nil, receipt{}, err
	}
	s, _ := db.Tip()
	from := (next%lanes%3 + next/lanes) % 4
	to := (from + 1) % 4
	fee := uint64(8) << (next % 3)
	raw, err := qledger.SignOne(w.keys[from], s.NetworkID(), p, coin, s.Validators()[to].Owner, utxo.AmountFromUint64(fee))
	if err != nil {
		return nil, receipt{}, err
	}
	return raw, receipt{Index: next, Hash: hex.EncodeToString(txHash(raw)), Fee: fee}, nil
}
