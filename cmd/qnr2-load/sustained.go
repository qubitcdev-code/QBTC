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
)

// Both the live and offline callers must explicitly select the same
// profile. An incomplete long run cannot satisfy a shorter grant count.
func (r *replay) selectSustained(seconds string) bool {
	if r.grants != sustainedLanes {
		return false
	}
	switch seconds {
	case "30":
		r.sustainedSeconds = 30
	case "300":
		r.sustainedSeconds = 300
	case "1800":
		r.sustainedSeconds = 1800
	default:
		return false
	}
	return true
}

func (r *replay) complete() bool {
	if r.grants <= 1 {
		return r.transfers > 0 && r.claims > 0
	}
	count := r.grants
	if r.sustainedSeconds != 0 {
		count = r.sustainedSeconds * sustainedRate
	}
	return r.claims == 0 && r.transfers == count
}

// follow is called after checking the signed successor of the parent and
// before applying that successor. Lookup supplies the exact signed coin,
// including the height at which the preceding transfer created it.
func (w *workload) follow(db *qledger.Store, parent []byte, next int) ([]byte, receipt, error) {
	const witness = mldsa65.PublicKeySize + mldsa65.SignatureSize
	if len(parent) <= witness || next < sustainedLanes {
		return nil, receipt{}, mismatch
	}
	body := parent[:len(parent)-witness]
	p := utxo.Outpoint{TxID: sha256.Sum256(append([]byte("QBTC/QNR2/tx\x00"), body...))}
	coin, err := db.Lookup(p)
	if err != nil {
		return nil, receipt{}, err
	}
	s, _ := db.Tip()
	from := (next%sustainedLanes%3 + next/sustainedLanes) % 4
	to := (from + 1) % 4
	fee := uint64(8) << (next % 3)
	raw, err := qledger.SignOne(w.keys[from], s.NetworkID(), p, coin, s.Validators()[to].Owner, utxo.AmountFromUint64(fee))
	if err != nil {
		return nil, receipt{}, err
	}
	return raw, receipt{Index: next, Hash: hex.EncodeToString(txHash(raw)), Fee: fee}, nil
}
