package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
)

func TestExplorerPublication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.html")
	h := explorerHistory{Chain: "</script><example>"}
	if err := h.publish(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(h.Chain)) || bytes.Contains(data, []byte("__QBTC_DATA__")) ||
		!bytes.Contains(data, []byte(`\u003c/script\u003e\u003cexample\u003e`)) {
		t.Fatal("expected HTML-escaped embedded data")
	}
	h.Chain = "different"
	if err := h.publish(path); !os.IsExist(err) {
		t.Fatalf("expected existing output error, got %v", err)
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(current, data) {
		t.Fatal("original report changed")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal("unexpected temporary files")
	}
}

func TestExplorerReconciliation(t *testing.T) {
	h := explorerHistory{Blocks: []explorerBlock{{Height: 1}}}
	s := utxo.Snapshot{State: utxo.State{Height: 1}}
	wrong := s
	wrong.Height = 2
	fees := s
	fees.BurnedFees = utxo.AmountFromUint64(1)
	outputs := s
	outputs.UTXOs = map[utxo.Outpoint]utxo.Output{{}: {Amount: utxo.AmountFromUint64(1)}}
	for _, bad := range []utxo.Snapshot{wrong, fees, outputs} {
		if err := h.reconcile(bad); err == nil {
			t.Fatal("accepted inconsistent explorer history")
		}
	}
}

func TestExplorerArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid export reached RPC")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "history.html")
	for _, args := range [][]string{
		{"--height", "0", "--out", path},
		{"--height", "10001", "--out", path},
		{"--height", "1"},
		{"--out", path},
		{"--height", "1", "--out", path, "extra"},
	} {
		var out bytes.Buffer
		args = append(args, "--manifest", filepath.Join("..", "..", "genesis", "testdata", "devnet-v2.json"), "--rpc", server.URL)
		if err := exportExplorer(t.Context(), args, &out); err == nil || out.Len() != 0 {
			t.Fatalf("unexpected output for %v: %q, %v", args, out.String(), err)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatal("invalid export left files")
	}
}
