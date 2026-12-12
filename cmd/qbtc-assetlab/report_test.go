package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestReportLocalRPC(t *testing.T) {
	for _, endpoint := range []string{"", "http://localhost:80", "http://0.0.0.0:28657", "https://127.0.0.1:80", "http://127.0.0.1:0", "http://127.0.0.1:80/foo", "http://[::1%lo]:80", "http://127.0.0.1:80?x=1"} {
		if _, err := (labNetwork{}).localRPC(endpoint); err == nil {
			t.Fatalf("unexpected endpoint %q", endpoint)
		}
	}
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	genesis := filepath.Join(testHomes(t), "node0", "config", "genesis.json")
	args := []string{"--rpc", server.URL, "--genesis", genesis, "--height", "1"}
	var out bytes.Buffer
	if err := reportCommand(t.Context(), args, &out); err == nil || out.Len() != 0 || calls.Load() != 0 {
		t.Fatal("accessed history without opt-in")
	}
	if err := reportCommand(t.Context(), append(args, "--experimental"), &out); err == nil || out.Len() != 0 || calls.Load() != 1 {
		t.Fatal("followed redirect or emitted incomplete report")
	}
}
