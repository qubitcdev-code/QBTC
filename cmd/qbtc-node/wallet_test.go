package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestWalletProvisioning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wallet.key")
	args := []string{"wallet-init", "--wallet", path}
	var output bytes.Buffer
	if err := run(t.Context(), args, nil, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	var wallet struct {
		OwnerID string `json:"owner_id"`
	}
	if err := json.Unmarshal(output.Bytes(), &wallet); err != nil {
		t.Fatal(err)
	}
	public, _, err := loadWallet(path)
	if err != nil {
		t.Fatal(err)
	}
	var packed [mldsa65.PublicKeySize]byte
	public.Pack(&packed)
	owner := utxo.OwnerID(packed)
	if wallet.OwnerID != hex.EncodeToString(owner[:]) {
		t.Fatal("public owner does not match the stored wallet")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := run(t.Context(), args, nil, &output, io.Discard); err == nil || output.Len() != 0 {
		t.Fatalf("reprovisioning returned %q and %v", output.Bytes(), err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("wallet was changed: %v", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadWallet(path); err == nil || !strings.Contains(err.Error(), "private regular file") {
		t.Fatalf("opened a wallet with public permissions: %v", err)
	}
}

func TestSignTransfer(t *testing.T) {
	public, private, err := mldsa65.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	unit := utxo.AmountFromUint64
	minus := func(a uint64) utxo.Amount {
		t.Helper()
		value, err := utxo.MaxAmount().Sub(unit(a))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	var publicBytes [mldsa65.PublicKeySize]byte
	public.Pack(&publicBytes)
	owner := utxo.OwnerID(publicBytes)
	previous := utxo.Output{Amount: utxo.MaxAmount(), ConditionType: utxo.ConditionMLDSA65, OwnerID: owner}
	network, recipient := utxo.Hash{1}, utxo.Hash{2}
	input := utxo.Outpoint{TxID: utxo.Hash{3}, Index: 4}

	for _, tc := range []struct {
		name   string
		amount utxo.Amount
		fee    utxo.Amount
		change utxo.Amount
	}{
		{"change", unit(10), unit(1), minus(11)},
		{"exact spend", minus(1), unit(1), unit(0)},
		{"zero fee", utxo.MaxAmount(), unit(0), unit(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := signTransfer(network, public, private, input, previous, recipient, tc.amount, tc.fee)
			if err != nil {
				t.Fatal(err)
			}
			retry, err := signTransfer(network, public, private, input, previous, recipient, tc.amount, tc.fee)
			if err != nil || !bytes.Equal(raw, retry) {
				t.Fatalf("retry changed transaction bytes: %v", err)
			}
			tx, err := utxo.DecodeTransaction(raw)
			if err != nil {
				t.Fatal(err)
			}
			if tx.NetworkID != network || len(tx.Inputs) != 1 || tx.Inputs[0] != input ||
				tx.Outputs[0] != (utxo.Output{Amount: tc.amount, OwnerID: recipient, ConditionType: utxo.ConditionMLDSA65}) {
				t.Fatal("transaction does not match the specified spend")
			}
			if tc.change.IsZero() && len(tx.Outputs) != 1 ||
				!tc.change.IsZero() && (len(tx.Outputs) != 2 ||
					tx.Outputs[1] != (utxo.Output{Amount: tc.change, OwnerID: owner, ConditionType: utxo.ConditionMLDSA65})) {
				t.Fatal("unexpected change output")
			}
			message, err := utxo.SpendMessage(tx.Body, 0, previous)
			if err != nil || tx.Witnesses[0].PublicKey != publicBytes ||
				!mldsa65.Verify(public, message, []byte(utxo.SpendContext), tx.Witnesses[0].Signature[:]) {
				t.Fatalf("invalid input signature: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		owner  utxo.Hash
		amount utxo.Amount
		fee    utxo.Amount
	}{
		{recipient, unit(10), unit(1)},
		{owner, unit(0), unit(1)},
		{owner, utxo.MaxAmount(), unit(1)},
		{owner, minus(1), unit(^uint64(0))},
	} {
		wrong := previous
		wrong.OwnerID = tc.owner
		if _, err := signTransfer(network, public, private, input, wrong, recipient, tc.amount, tc.fee); err == nil {
			t.Errorf("accepted bad spend with owner %x, amount %s and fee %s", tc.owner, tc.amount, tc.fee)
		}
	}
}
