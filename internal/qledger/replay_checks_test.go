package qledger

import (
	"errors"
	"runtime"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestReplaySpendOwnership(t *testing.T) {
	pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{37})
	var witness utxo.Witness
	pk.Pack(&witness.PublicKey)
	owner := utxo.OwnerID(witness.PublicKey)
	message := utxo.Hash{49}
	if err := mldsa65.SignTo(sk, message[:], []byte(spendContext), false, witness.Signature[:]); err != nil {
		t.Fatal(err)
	}
	original := witness
	var checks replayChecks
	if !checks.finish() || checks.pending != nil {
		t.Fatal("empty group allocated a workspace")
	}
	for _, n := range []int{1, 31, 32, 33, utxo.MaxBlockInputs, 3} {
		for i := 0; i < n; i++ {
			witness = original
			if err := checks.stage(owner, message, &witness); err != nil {
				t.Fatal(err)
			}
			witness = utxo.Witness{}
		}
		if len(checks.pending) != n || cap(checks.pending) != utxo.MaxBlockInputs {
			t.Fatal("unexpected workspace size")
		}
		if n == utxo.MaxBlockInputs {
			if err := checks.stage(owner, message, &original); !errors.Is(err, utxo.ErrBlockLimit) {
				t.Fatalf("extra spend returned %v", err)
			}
		}
		if !checks.finish() || len(checks.pending) != 0 {
			t.Fatalf("owned witnesses changed at %d checks", n)
		}
		for _, slot := range checks.pending[:cap(checks.pending)] {
			if slot != (replaySpend{}) {
				t.Fatal("witness retained between blocks")
			}
		}
	}
}

func TestReplaySpendGroupFailure(t *testing.T) {
	pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{41})
	var valid utxo.Witness
	pk.Pack(&valid.PublicKey)
	owner := utxo.OwnerID(valid.PublicKey)
	message := utxo.Hash{33}
	if err := mldsa65.SignTo(sk, message[:], []byte(spendContext), false, valid.Signature[:]); err != nil {
		t.Fatal(err)
	}
	var checks replayChecks
	for _, n := range []int{31, 32, 33, utxo.MaxBlockInputs} {
		for _, bad := range []int{0, n/2 - 1, n / 2, n - 1} {
			for i := 0; i < n; i++ {
				w := valid
				if i == bad {
					w.Signature[0] ^= 1
				}
				if err := checks.stage(owner, message, &w); err != nil {
					t.Fatal(err)
				}
			}
			if checks.finish() || len(checks.pending) != 0 {
				t.Fatalf("accepted or retained invalid spend %d of %d", bad, n)
			}
			for _, slot := range checks.pending[:cap(checks.pending)] {
				if slot != (replaySpend{}) {
					t.Fatal("witness retained after failed verification")
				}
			}
		}
	}
	if err := checks.stage(utxo.Hash{}, message, &valid); err != nil || checks.finish() {
		t.Fatal("unexpected owner accepted")
	}
	if err := checks.stage(owner, utxo.Hash{1}, &valid); err != nil || checks.finish() {
		t.Fatal("unexpected message accepted")
	}
}

func TestReplayChecksRoute(t *testing.T) {
	var checks replayChecks
	var off *replayChecks
	for _, n := range []int{0, 1, 31, 32, 33, 127, 128} {
		if off.forBlock(n) != nil {
			t.Fatal("enabled staging without private replay")
		}
		got := checks.forBlock(n)
		want := n >= 32 && runtime.GOMAXPROCS(0) > 1
		if (got != nil) != want || (got != nil && got != &checks) {
			t.Fatalf("unexpected workspace at %d transactions", n)
		}
	}
	if err := checks.stage(utxo.Hash{}, utxo.Hash{}, &utxo.Witness{}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 31, 32, 128} {
		_, changes, err := (State{}).executeBlock(func([]byte) ([]byte, error) {
			t.Fatal("read with a pending group")
			return nil, nil
		}, Block{Height: 1, Hash: utxo.Hash{1}, Transactions: make([][]byte, n)}, &checks)
		if !errors.Is(err, errInvalid) || changes != nil || len(checks.pending) != 1 {
			t.Fatal("accepted or dropped a pending group")
		}
	}
}
