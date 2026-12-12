package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
)

func TestBalanceOwnerOutputs(t *testing.T) {
	owner, other := utxo.Hash{0xaa}, utxo.Hash{0xbb}
	first, second := utxo.Hash{1}, utxo.Hash{2}
	output := func(id utxo.Hash, units uint64) utxo.Output {
		return utxo.Output{OwnerID: id, ConditionType: utxo.ConditionMLDSA65, Amount: utxo.AmountFromUint64(units)}
	}
	state := utxo.Snapshot{
		State: utxo.State{Height: 7, AppHash: utxo.Hash{0xcc}},
		UTXOs: map[utxo.Outpoint]utxo.Output{
			{TxID: second, Index: 0}: output(owner, math.MaxUint64),
			{TxID: first, Index: 10}: output(owner, 2),
			{TxID: first, Index: 2}:  output(owner, 1),
			{TxID: second, Index: 1}: output(other, 1),
		},
	}
	record := func(id, tx utxo.Hash, index uint32, amount string) abciapp.OutputRecord {
		return abciapp.OutputRecord{OwnerID: fmt.Sprintf("%x", id), TxID: fmt.Sprintf("%x", tx),
			Index: index, Amount: amount, ConditionType: utxo.ConditionMLDSA65}
	}
	for _, tc := range []struct {
		name         string
		id           utxo.Hash
		atomic, qbtc string
		outputs      []abciapp.OutputRecord
	}{
		{"above uint64", owner, "18446744073709551618", "18.446744073709551618", []abciapp.OutputRecord{
			record(owner, first, 2, "1"), record(owner, first, 10, "2"), record(owner, second, 0, "18446744073709551615"),
		}},
		{"one atom", other, "1", "0.000000000000000001", []abciapp.OutputRecord{record(other, second, 1, "1")}},
		{"empty", utxo.Hash{0xdd}, "0", "0", []abciapp.OutputRecord{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := writeBalance(&out, "qbtc-test", state, tc.id); err != nil {
				t.Fatal(err)
			}
			var got struct {
				Chain   string                 `json:"chain_id"`
				Height  uint64                 `json:"execution_height"`
				AppHash string                 `json:"app_hash"`
				Owner   string                 `json:"owner_id"`
				Count   *int                   `json:"unspent_count"`
				Outputs []abciapp.OutputRecord `json:"unspent_outputs"`
				Atomic  string                 `json:"balance_atomic"`
				QBTC    string                 `json:"balance_qbtc"`
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Chain != "qbtc-test" || got.Height != state.Height || got.AppHash != fmt.Sprintf("%x", state.AppHash) ||
				got.Owner != fmt.Sprintf("%x", tc.id) || got.Count == nil || *got.Count != len(tc.outputs) ||
				got.Outputs == nil || !slices.Equal(got.Outputs, tc.outputs) || got.Atomic != tc.atomic || got.QBTC != tc.qbtc {
				t.Fatalf("unexpected balance receipt: %s", out.String())
			}
		})
	}
}

func TestBalanceRejectsOverflowWithoutOutput(t *testing.T) {
	owner := utxo.Hash{1}
	state := utxo.Snapshot{UTXOs: map[utxo.Outpoint]utxo.Output{
		{TxID: utxo.Hash{1}}: {OwnerID: owner, Amount: utxo.MaxAmount(), ConditionType: utxo.ConditionMLDSA65},
		{TxID: utxo.Hash{2}}: {OwnerID: owner, Amount: utxo.AmountFromUint64(1), ConditionType: utxo.ConditionMLDSA65},
	}}
	var out bytes.Buffer
	if err := writeBalance(&out, "qbtc-test", state, owner); err == nil || out.Len() != 0 {
		t.Fatalf("unexpected output %q, error %v", out.String(), err)
	}
}

func TestBalanceInvalidArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid arguments reached RPC")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	manifest := filepath.Join("..", "..", "genesis", "testdata", "devnet-v2.json")
	owner := strings.Repeat("ab", 32)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing manifest", []string{"--owner-id", owner, "--height", "1"}},
		{"missing owner", []string{"--manifest", manifest, "--height", "1"}},
		{"short owner", []string{"--manifest", manifest, "--owner-id", "ab", "--height", "1"}},
		{"nonhex owner", []string{"--manifest", manifest, "--owner-id", strings.Repeat("zz", 32), "--height", "1"}},
		{"missing height", []string{"--manifest", manifest, "--owner-id", owner}},
		{"zero height", []string{"--manifest", manifest, "--owner-id", owner, "--height", "0"}},
		{"negative height", []string{"--manifest", manifest, "--owner-id", owner, "--height", "-1"}},
		{"no successor", []string{"--manifest", manifest, "--owner-id", owner, "--height", "9223372036854775807"}},
		{"height overflow", []string{"--manifest", manifest, "--owner-id", owner, "--height", "9223372036854775808"}},
		{"extra argument", []string{"--manifest", manifest, "--owner-id", owner, "--height", "1", "extra"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			args := append([]string{"balance", "--rpc", server.URL}, tc.args...)
			if err := run(t.Context(), args, nil, &out, io.Discard); err == nil || out.Len() != 0 {
				t.Fatalf("unexpected output %q, error %v", out.String(), err)
			}
		})
	}
}

func TestBalanceMissingProof(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "commit unavailable", http.StatusNotFound)
	}))
	defer server.Close()
	args := []string{"balance", "--rpc", server.URL, "--manifest", filepath.Join("..", "..", "genesis", "testdata", "devnet-v2.json"),
		"--height", "1", "--owner-id", strings.Repeat("ab", 32)}
	var out bytes.Buffer
	err := run(t.Context(), args, nil, &out, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "read commit at height 1") || out.Len() != 0 {
		t.Fatalf("expected missing commit and no output, got %q, error %v", out.String(), err)
	}
}
