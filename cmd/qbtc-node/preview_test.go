package main

import (
	"bytes"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
)

func TestSelectInputsOrder(t *testing.T) {
	owner := utxo.Hash{1}
	state := utxo.Snapshot{UTXOs: make(map[utxo.Outpoint]utxo.Output)}
	add := func(tx byte, index uint32, amount uint64) utxo.Outpoint {
		point := utxo.Outpoint{TxID: utxo.Hash{tx}, Index: index}
		state.UTXOs[point] = utxo.Output{OwnerID: owner, ConditionType: utxo.ConditionMLDSA65, Amount: utxo.AmountFromUint64(amount)}
		return point
	}
	large := add(3, 0, 10)
	last := add(2, 0, 7)
	middle := add(1, 10, 7)
	first := add(1, 2, 7)
	small := add(4, 0, 4)
	state.UTXOs[utxo.Outpoint{TxID: utxo.Hash{5}}] = utxo.Output{
		OwnerID: utxo.Hash{2}, ConditionType: utxo.ConditionMLDSA65, Amount: utxo.AmountFromUint64(11),
	}
	state.UTXOs[utxo.Outpoint{TxID: utxo.Hash{6}}] = utxo.Output{
		OwnerID: owner, ConditionType: 255, Amount: utxo.AmountFromUint64(12),
	}
	for _, tc := range []struct {
		name        string
		cost, total uint64
		want        []utxo.Outpoint
	}{
		{"smallest sufficient", 1, 4, []utxo.Outpoint{small}},
		{"single tie with change", 5, 7, []utxo.Outpoint{first}},
		{"exact single tie", 7, 7, []utxo.Outpoint{first}},
		{"prefer one over combination", 8, 10, []utxo.Outpoint{large}},
		{"ignore other owner", 11, 17, []utxo.Outpoint{large, first}},
		{"ignore unsupported condition", 12, 17, []utxo.Outpoint{large, first}},
		{"exact multi", 17, 17, []utxo.Outpoint{large, first}},
		{"index then next transaction", 25, 31, []utxo.Outpoint{large, first, middle, last}},
		{"all eligible", 35, 35, []utxo.Outpoint{large, first, middle, last, small}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 16 {
				selected, total, err := selectInputs(state, owner, utxo.AmountFromUint64(tc.cost))
				if err != nil || !slices.Equal(selected, tc.want) || total != utxo.AmountFromUint64(tc.total) {
					t.Fatalf("got %v, total %s, error %v, want %v, total %d", selected, total, err, tc.want, tc.total)
				}
			}
		})
	}
}

func TestSelectInputsWideAmount(t *testing.T) {
	owner := utxo.Hash{1}
	bigPoint, smallPoint := utxo.Outpoint{Index: 1}, utxo.Outpoint{Index: 2}
	state := utxo.Snapshot{UTXOs: map[utxo.Outpoint]utxo.Output{
		bigPoint:   {Amount: utxo.AmountFromUint64(math.MaxUint64), OwnerID: owner, ConditionType: utxo.ConditionMLDSA65},
		smallPoint: {Amount: utxo.AmountFromUint64(1), OwnerID: owner, ConditionType: utxo.ConditionMLDSA65},
	}}
	cost, err := utxo.ParseAmount("18446744073709551616")
	if err != nil {
		t.Fatal(err)
	}
	selected, total, err := selectInputs(state, owner, cost)
	if err != nil || total != cost || !slices.Equal(selected, []utxo.Outpoint{bigPoint, smallPoint}) {
		t.Fatalf("got %v, total %s, error %v", selected, total, err)
	}
}

func TestSelectInputsRejectsInvalidTotals(t *testing.T) {
	owner := utxo.Hash{1}
	almostMax, err := utxo.MaxAmount().Sub(utxo.AmountFromUint64(1))
	if err != nil {
		t.Fatal(err)
	}
	state := utxo.Snapshot{UTXOs: map[utxo.Outpoint]utxo.Output{
		{Index: 1}: {Amount: almostMax, OwnerID: owner, ConditionType: utxo.ConditionMLDSA65},
		{Index: 2}: {Amount: utxo.AmountFromUint64(2), OwnerID: owner, ConditionType: utxo.ConditionMLDSA65},
	}}
	for _, cost := range []utxo.Amount{{}, utxo.MaxAmount()} {
		points, total, err := selectInputs(state, owner, cost)
		if err == nil || len(points) != 0 || !total.IsZero() {
			t.Fatalf("cost %s: unexpected selection %v, total %s, error %v", cost, points, total, err)
		}
	}
}

func TestSelectInputsLimitAndInsufficientFunds(t *testing.T) {
	owner := utxo.Hash{1}
	state := utxo.Snapshot{UTXOs: make(map[utxo.Outpoint]utxo.Output)}
	var points []utxo.Outpoint
	for i := range utxo.MaxInputs + 1 {
		point := utxo.Outpoint{TxID: utxo.Hash{1}, Index: uint32(i)}
		state.UTXOs[point] = utxo.Output{Amount: utxo.AmountFromUint64(1), OwnerID: owner, ConditionType: utxo.ConditionMLDSA65}
		points = append(points, point)
	}
	cost := utxo.AmountFromUint64(utxo.MaxInputs)
	selected, total, err := selectInputs(state, owner, cost)
	if err != nil || total != cost || !slices.Equal(selected, points[:utxo.MaxInputs]) {
		t.Fatalf("input limit should be inclusive, got %v, total %s, error %v", selected, total, err)
	}
	for _, tc := range []struct {
		cost   uint64
		notice string
	}{
		{utxo.MaxInputs + 1, "16"},
		{utxo.MaxInputs + 2, "insufficient"},
	} {
		if _, _, err := selectInputs(state, owner, utxo.AmountFromUint64(tc.cost)); err == nil || !strings.Contains(err.Error(), tc.notice) {
			t.Errorf("cost %d: got %v, want diagnostic containing %q", tc.cost, err, tc.notice)
		}
	}
}

func TestWalletPreviewInvalidArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid request reached RPC")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	valid := []string{"--rpc", server.URL, "--manifest", filepath.Join("..", "..", "genesis", "testdata", "devnet-v2.json"),
		"--height", "1", "--owner-id", strings.Repeat("ab", 32), "--to", strings.Repeat("cd", 32), "--amount", "1", "--fee", "1"}
	for _, tc := range []struct{ name, flag, value string }{
		{"missing manifest", "--manifest", ""},
		{"missing height", "--height", ""},
		{"zero height", "--height", "0"},
		{"negative height", "--height", "-1"},
		{"no successor", "--height", "9223372036854775807"},
		{"missing owner", "--owner-id", ""},
		{"short owner", "--owner-id", "01"},
		{"missing recipient", "--to", ""},
		{"nonhex recipient", "--to", strings.Repeat("gg", 32)},
		{"missing amount", "--amount", ""},
		{"zero amount", "--amount", "0"},
		{"decimal amount", "--amount", "0.01"},
		{"noncanonical amount", "--amount", "01"},
		{"missing fee", "--fee", ""},
		{"negative fee", "--fee", "-1"},
		{"noncanonical fee", "--fee", "01"},
		{"amount plus fee overflow", "--amount", utxo.MaxAmount().String()},
		{"fee out of range", "--fee", "92233720368547758070000000001"},
		{"wallet flag", "--wallet", "wallet.json"},
		{"extra argument", "", "extra"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := slices.Clone(valid)
			i := slices.Index(args, tc.flag)
			switch {
			case tc.flag == "":
				args = append(args, tc.value)
			case i < 0:
				args = append(args, tc.flag, tc.value)
			case tc.value == "":
				args = slices.Delete(args, i, i+2)
			default:
				args[i+1] = tc.value
			}
			var out bytes.Buffer
			if err := walletPreview(t.Context(), args, &out); err == nil || out.Len() != 0 {
				t.Fatalf("unexpected preview output %q, error %v", out.String(), err)
			}
		})
	}
}
