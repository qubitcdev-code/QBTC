package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
)

func TestPrivateWallet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.wallet")
	var buf bytes.Buffer
	args := []string{"--wallet", path}
	if walletInit(args, &buf) == nil {
		t.Fatal("missing opt-in")
	}
	args = append(args, "--experimental")
	requireOK(t, walletInit(args, &buf))
	owner, _, err := loadWallet(path)
	requireOK(t, err)
	var out map[string]string
	requireOK(t, json.Unmarshal(buf.Bytes(), &out))
	if len(out) != 1 || out["owner_id"] != hex.EncodeToString(owner[:]) {
		t.Fatal("unexpected wallet output")
	}
	before := read(t, path)
	buf.Reset()
	if walletInit(args, &buf) == nil || buf.Len() != 0 || !bytes.Equal(before, read(t, path)) {
		t.Fatal("replaced existing wallet")
	}
	link := path + ".link"
	requireOK(t, os.Symlink(path, link))
	if _, _, err = loadWallet(link); err == nil {
		t.Fatal("followed wallet symlink")
	}
	requireOK(t, os.Chmod(path, 0644))
	if _, _, err = loadWallet(path); err == nil {
		t.Fatal("accepted public file")
	}
	requireOK(t, os.Chmod(path, 0600))
	for _, bad := range [][]byte{before[:len(before)-1], append(before, 0), append([]byte("QBTC-TEST-WALLET-v1\x00"), make([]byte, 32)...)} {
		requireOK(t, os.WriteFile(path, bad, 0600))
		if _, _, err = loadWallet(path); err == nil {
			t.Fatal("accepted non-lab wallet")
		}
	}
}

func TestPaymentRejectsInvalidAmounts(t *testing.T) {
	for _, field := range []string{"--fee", "--quantity"} {
		for _, bad := range []string{"", "-1", "0", "01", "1.0", "1e3", strings.Repeat("9", 80)} {
			args := []string{"--experimental", "--wallet", "unused", "--height", "1", "--genesis", "unused", "--fee", "1", "--quantity", "1", field, bad}
			var out bytes.Buffer
			err := paymentCommand(t.Context(), "issue", args, &out)
			if err == nil || err.Error() != "invalid "+field[2:] || out.Len() != 0 {
				t.Fatalf("unexpected error for %s %q: %v", field, bad, err)
			}
		}
	}
	for _, bad := range []string{"", strings.Repeat("0", 64), strings.Repeat("AA", 32), "1234"} {
		if _, err := parseID(bad); err == nil {
			t.Fatal("accepted invalid ID")
		}
	}
}

type admissionStub struct {
	assetlab.History
	admission *core.ResultBroadcastTx
	found     *core.ResultTx
	cancel    context.CancelFunc
	calls     int
}

func (s *admissionStub) BroadcastTxSync(context.Context, types.Tx) (*core.ResultBroadcastTx, error) {
	s.calls++
	return s.admission, nil
}
func (s *admissionStub) Tx(context.Context, []byte, bool) (*core.ResultTx, error) {
	s.cancel()
	return s.found, nil
}
func (s *admissionStub) Status(context.Context) (*core.ResultStatus, error) {
	return nil, errors.New("no signed successor")
}

func TestAdmissionIsNotConfirmation(t *testing.T) {
	wire := types.Tx("example")
	for _, tc := range []struct {
		name     string
		response *core.ResultBroadcastTx
		found    *core.ResultTx
		want     string
	}{
		{"missing", nil, nil, "outcome unknown"},
		{"rejected", &core.ResultBroadcastTx{Code: 1, Hash: wire.Hash()}, nil, "admission rejected"},
		{"wrong rejection", &core.ResultBroadcastTx{Code: 1}, nil, "unverified admission"},
		{"different hash", &core.ResultBroadcastTx{Hash: []byte("other")}, nil, "unverified admission"},
		{"interrupted", &core.ResultBroadcastTx{Hash: wire.Hash()}, nil, "context canceled"},
		{"different bytes", &core.ResultBroadcastTx{Hash: wire.Hash()}, &core.ResultTx{Height: 3, Hash: wire.Hash(), Tx: types.Tx("other")}, "unexpected indexed"},
		{"no successor", &core.ResultBroadcastTx{Hash: wire.Hash()}, &core.ResultTx{Height: 3, Hash: wire.Hash(), Tx: wire}, "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := &admissionStub{admission: tc.response, found: tc.found, cancel: cancel}
			p := payment{Status: "preview", At: 2, TransportHash: hex.EncodeToString(wire.Hash())}
			err := broadcast(ctx, client, nil, wire, &p)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), p.TransportHash) || p.Status == "confirmed" || p.Height != 0 || client.calls != 1 {
				t.Fatalf("unexpected result: %+v, %v", p, err)
			}
		})
	}
}
