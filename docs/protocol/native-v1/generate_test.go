package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
)

func TestReproduce(t *testing.T) {
	expected, err := os.ReadFile("../testdata/native-v1/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(generate(), expected) {
		t.Fatal("QNR1 fixture changed")
	}
}

// Inspect the signed bytes independently using the existing body codec.
func TestSignatures(t *testing.T) {
	v := example()
	for _, tc := range []struct {
		tx      spend
		h       int
		context string
	}{
		{v.Transfer, 1, "QBTC/QNR1"}, {v.WrongDomain, 1, "QBTC/TX/v2"}, {v.RewardSpend, 3, "QBTC/QNR1"},
	} {
		raw, err := hex.DecodeString(tc.tx.Raw)
		if err != nil || !bytes.HasPrefix(raw, []byte("QNR1")) {
			t.Fatal("bad wire prefix")
		}
		if _, err := utxo.DecodeTransaction(raw); err == nil {
			t.Fatal("v2 accepted QNR1")
		}
		if _, err := assetlab.Decode(raw); err == nil {
			t.Fatal("QAL1 accepted QNR1")
		}
		tx, err := utxo.DecodeTransaction(raw[4:])
		if err != nil || id(tx.NetworkID) != v.Network || len(tx.Inputs) != 1 || len(tx.Outputs) != 1 || tx.Inputs[0].Index != 0 {
			t.Fatal("invalid fixture body", err)
		}
		coin, ok := v.States[tc.h-1].Unspent[id(tx.Inputs[0].TxID)]
		w := tx.Witnesses[0]
		if !ok || coin.First > uint64(tc.h) || id(utxo.OwnerID(w.PublicKey)) != coin.Owner {
			t.Fatal("invalid prevout")
		}
		if tc.h == 3 {
			if _, ok := v.States[1].Unspent[id(tx.Inputs[0].TxID)]; ok || coin.First != 3 {
				t.Fatal("reward available too early")
			}
		}
		body := raw[:len(raw)-len(w.PublicKey)-len(w.Signature)]
		if sha256.Sum256(append([]byte("QBTC/QNR1/tx\x00"), body...)) != tc.tx.ID {
			t.Fatal("wrong ID")
		}
		msg := append([]byte("QBTC/QNR1/spend\x00"), body...)
		msg = append(msg, 0, 0, 0, 0)
		d := sha256.Sum256(append(msg, coin.encode()...))
		var pk mldsa65.PublicKey
		pk.Unpack(&w.PublicKey)
		if d != tc.tx.Digest || !mldsa65.Verify(&pk, d[:], []byte(tc.context), w.Signature[:]) {
			t.Fatal("signature mismatch")
		}
		if mldsa65.Verify(&pk, d[:], []byte("QBTC/QNR1"), w.Signature[:]) != (tc.context == "QBTC/QNR1") {
			t.Fatal("incorrect domain acceptance")
		}
		out := v.States[tc.h].Unspent[tc.tx.ID]
		if tx.Outputs[0].Amount != utxo.AmountFromUint64(out.Value) || id(tx.Outputs[0].OwnerID) != out.Owner || coin.Value-out.Value != v.States[tc.h].Burned-v.States[tc.h-1].Burned {
			t.Fatal("transfer effects differ")
		}
	}
	if v.Transfer.ID != v.WrongDomain.ID || v.Transfer.Digest != v.WrongDomain.Digest {
		t.Fatal("domain case changed body")
	}
}

func TestRequestBinding(t *testing.T) {
	f, v := genesis(), example()
	s := v.States[2]
	r := f.request(s)
	if fingerprint(r) != s.Request || r.DecidedLastCommit.Votes[3].BlockIdFlag != cmt.BlockIDFlagAbsent {
		t.Fatal("unexpected height two request")
	}
	r.Time = r.Time.Add(time.Nanosecond)
	if fingerprint(r) == s.Request || fingerprint(r) != v.Conflict {
		t.Fatal("time not bound")
	}
	r = f.request(s)
	r.DecidedLastCommit.Votes[3].BlockIdFlag = cmt.BlockIDFlagCommit
	if fingerprint(r) == s.Request || fingerprint(f.request(s, v.RewardSpend)) == s.Request {
		t.Fatal("votes or transactions not bound")
	}
}
