package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubitcdev-code/QBTC/genesis"
)

func TestGenesisCommand(t *testing.T) {
	const expectedChainID = "qbtc-YVfld5GoiOwsO_qR9S0-kdcx6Gi-30NKiy6NAL1kQe4"
	fixture := filepath.Join("..", "..", "genesis", "testdata", "devnet-v2.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	reformatted := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(reformatted, append([]byte("\n "), raw...), 0600); err != nil {
		t.Fatal(err)
	}

	var original, alternate bytes.Buffer
	if err := run(t.Context(), []string{"genesis", "--manifest", fixture}, nil, &original, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"genesis", "--manifest", reformatted}, nil, &alternate, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original.Bytes(), alternate.Bytes()) {
		t.Fatal("equivalent manifests produced different genesis documents")
	}
	manifest, engine, err := genesis.ParseCometGenesis(original.Bytes())
	if err != nil {
		t.Fatalf("validate command output: %v", err)
	}
	if engine.ChainID != expectedChainID || manifest.ChainID() != expectedChainID {
		t.Fatalf("generated chain ID %q, want %q", engine.ChainID, expectedChainID)
	}
}

func TestGenesisCommandErrors(t *testing.T) {
	dir := t.TempDir()
	invalid := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(invalid, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		args   []string
		notice string
	}{
		{"missing command", nil, "expected a command"},
		{"unknown command", []string{"status"}, "unknown command"},
		{"missing manifest", []string{"genesis"}, "expected a manifest path"},
		{"missing file", []string{"genesis", "--manifest", filepath.Join(dir, "missing.json")}, "read QBTC genesis manifest"},
		{"invalid manifest", []string{"genesis", "--manifest", invalid}, "validate QBTC genesis manifest"},
		{"unknown option", []string{"genesis", "--other"}, "flag provided but not defined"},
		{"unexpected argument", []string{"genesis", "--manifest", invalid, "extra"}, "expected a manifest path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			err := run(t.Context(), tc.args, nil, &output, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.notice) || output.Len() != 0 {
				t.Fatalf("output %q, error %v, want empty output and a %q diagnostic", output.String(), err, tc.notice)
			}
		})
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"genesis", "--help"}} {
		var output bytes.Buffer
		if err := run(context.Background(), args, nil, &output, io.Discard); err != nil || output.String() != usage {
			t.Fatalf("help with %v returned %q and error %v", args, output.String(), err)
		}
	}
}

func TestAmountCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--atomic", "18446744073709551616"}, "{\"atomic_units\":\"18446744073709551616\",\"qbtc\":\"18.446744073709551616\"}\n"},
		{[]string{"--qbtc", "0.000000000000000001"}, "{\"atomic_units\":\"1\",\"qbtc\":\"0.000000000000000001\"}\n"},
		{[]string{"--qbtc", "0.0000000000000000001"}, ""},
		{[]string{"--atomic", "0", "--qbtc", ""}, ""},
	} {
		var output bytes.Buffer
		err := run(t.Context(), append([]string{"amount"}, tc.args...), nil, &output, io.Discard)
		if (err != nil) != (tc.want == "") || output.String() != tc.want {
			t.Errorf("amount %v: got %q, %v; want %q", tc.args, output.String(), err, tc.want)
		}
	}
}
