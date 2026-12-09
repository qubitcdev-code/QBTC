//go:build devnet_integration

package devnet

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	circl "github.com/cloudflare/circl/sign/mldsa/mldsa65"
	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/p2p"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

func TestObserverStartSyncAndRestart(t *testing.T) {
	binary := buildNodeBinary(t)
	manifest, validators := makeNetwork(t)
	verifier := NewVerifier(manifest)
	for _, validator := range validators {
		validator.start(t)
	}
	healthy := validators[0]
	waitHeight(t, healthy, 5)

	raw, _, _, change := signedDevnetTransfer(t, manifest, testQBTC(t, 10))
	height, txID, first := confirmTransfer(t, healthy, manifest, verifier, raw)
	observer := newObserver(t, manifest, healthy)
	manifestFile := filepath.Join(observer.home, "config", "manifest.json")
	if err := os.WriteFile(manifestFile, manifest.CanonicalJSON(), 0600); err != nil {
		t.Fatal(err)
	}
	config := cfg.DefaultConfig().SetRoot(observer.home)
	for _, path := range []string{config.NodeKeyFile(), filepath.Join(config.DBDir(), "utxo.db")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("observer must start without %s, stat error %v", filepath.Base(path), err)
		}
	}
	start := func() {
		t.Helper()
		observer.startCommand(t, exec.Command(binary, "start", "--home", observer.home, "--peers", observer.settings.Peers,
			"--rpc-listen", observer.settings.RPC, "--p2p-listen", observer.settings.P2P))
	}
	start()
	verifyAnchor(t, observer, verifier, first)
	_, firstResults := committedTransfer(t, observer, raw, first)
	firstResultHash, err := ResultCommitment(1, firstResults)
	if err != nil {
		t.Fatal(err)
	}
	firstStatus := checkObserver(t, observer, manifest, first, testQBTC(t, 1))
	verifyObserverCommand(t, binary, observer, manifestFile, raw, first, firstResultHash)
	key, err := p2p.LoadNodeKey(config.NodeKeyFile())
	if err != nil || key.ID() != firstStatus {
		t.Fatalf("observer identity does not match its persisted P2P key: %v", err)
	}
	for _, path := range []string{config.PrivValidatorKeyFile(), config.PrivValidatorStateFile()} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("observer created validator material at %s: %v", filepath.Base(path), err)
		}
	}

	observer.stop(t)
	secondRaw := signDevnetChangeSpend(t, manifest, utxo.Outpoint{TxID: txID, Index: 1}, change)
	secondHeight, _, second := confirmTransfer(t, healthy, manifest, verifier, secondRaw)
	if secondHeight <= height {
		t.Fatal("second transfer did not advance the network while the observer was offline")
	}
	start()
	verifyAnchor(t, observer, verifier, second)
	_, secondResults := committedTransfer(t, observer, secondRaw, second)
	secondResultHash, err := ResultCommitment(1, secondResults)
	if err != nil {
		t.Fatal(err)
	}
	if restartedID := checkObserver(t, observer, manifest, second, testQBTC(t, 2)); restartedID != firstStatus {
		t.Fatalf("observer identity changed after restart: %s to %s", firstStatus, restartedID)
	}
	verifyObserverCommand(t, binary, observer, manifestFile, secondRaw, second, secondResultHash)
	t.Logf("observer %s verified transfer heights %d and %d across restart", firstStatus, height, secondHeight)
}

func buildNodeBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "qbtc-node")
	build := exec.CommandContext(t.Context(), "go", "build", "-race", "-o", binary, "./cmd/qbtc-node")
	build.Dir = ".."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build QBTC node: %v\n%s", err, output)
	}
	return binary
}

func newObserver(t *testing.T, manifest *genesis.Manifest, peer *localNode) *localNode {
	t.Helper()
	reserve := func() net.Listener {
		t.Helper()
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return listener
	}
	first := reserve()
	defer first.Close()
	second := reserve()
	defer second.Close()
	home := t.TempDir()
	config := cfg.DefaultConfig().SetRoot(home)
	if err := os.MkdirAll(filepath.Dir(config.GenesisFile()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := manifest.CometGenesis().SaveAs(config.GenesisFile()); err != nil {
		t.Fatal(err)
	}
	settings := settings{RPC: first.Addr().String(), P2P: second.Addr().String(),
		Peers: string(peer.nodeID) + "@" + peer.settings.P2P}
	client, err := rpc.New("http://"+settings.RPC, "/websocket")
	if err != nil {
		t.Fatal(err)
	}
	n := &localNode{home: home, settings: settings, client: client}
	t.Cleanup(func() { n.stop(t) })
	return n
}

func checkObserver(t *testing.T, observer *localNode, manifest *genesis.Manifest, expected utxo.Snapshot, fee utxo.Amount) p2p.ID {
	t.Helper()
	statusContext, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	status, err := observer.client.Status(statusContext)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if status.NodeInfo.Network != manifest.ChainID() || status.ValidatorInfo.VotingPower != 0 {
		t.Fatalf("unexpected observer network or voting power: %s, %d", status.NodeInfo.Network, status.ValidatorInfo.VotingPower)
	}
	got := waitState(t, observer, int64(expected.Height))
	checkState(t, got, expected)
	requireFees(t, got, fee)

	// Anchor the observer's exact reported application height, even if it has
	// advanced past the transfer by the time the diagnostic snapshot arrives.
	height := int64(got.ExecutionHeight)
	waitHeight(t, observer, height+1)
	ctx, end := context.WithTimeout(t.Context(), 15*time.Second)
	defer end()
	replayed := replayThrough(t, ctx, observer, manifest, height)
	checkState(t, got, replayed)
	return status.NodeInfo.ID()
}

func verifyObserverCommand(t *testing.T, binary string, observer *localNode, manifestFile string, raw []byte, want utxo.Snapshot, resultsHash []byte) {
	t.Helper()
	_, transportID, err := utxo.TransactionIDs(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "verify", "--manifest", manifestFile, "--rpc", "http://"+observer.settings.RPC,
		"--height", fmt.Sprint(want.Height), "--tx-hash", hex.EncodeToString(transportID[:]))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("independent observer verification: %v\n%s", err, output)
	}
	var report struct {
		Height      uint64 `json:"execution_height"`
		AppHash     string `json:"app_hash"`
		BlockHash   string `json:"block_hash"`
		ResultsHash string `json:"results_hash"`
		TxHash      string `json:"transaction_hash"`
	}
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatal(err)
	}
	if report.Height != want.Height || report.AppHash != hex.EncodeToString(want.AppHash[:]) ||
		report.BlockHash != hex.EncodeToString(want.LastBlockHash[:]) || report.ResultsHash != hex.EncodeToString(resultsHash) ||
		report.TxHash != hex.EncodeToString(transportID[:]) {
		t.Fatalf("unexpected independent verification report: %s", output)
	}

	command = exec.CommandContext(ctx, binary, "verify", "--manifest", manifestFile, "--rpc", "http://"+observer.settings.RPC,
		"--height", fmt.Sprint(want.Height), "--tx-hash", hex.EncodeToString(make([]byte, len(transportID))))
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if stdout, err := command.Output(); err == nil || len(stdout) != 0 || !bytes.Contains(stderr.Bytes(), []byte("was not committed")) {
		t.Fatalf("verification accepted an absent transfer: %v, stdout %q, stderr %q", err, stdout, stderr.String())
	}
}

func signDevnetChangeSpend(t *testing.T, manifest *genesis.Manifest, input utxo.Outpoint, previous utxo.Output) []byte {
	t.Helper()
	alice, secret := circl.NewKeyFromSeed(&[circl.SeedSize]byte{1})
	output := previous
	output.Amount = testChange(t, previous.Amount, utxo.Amount{}, testQBTC(t, 1))
	body := utxo.Body{
		NetworkID: manifest.NetworkID(), Inputs: []utxo.Outpoint{input}, Outputs: []utxo.Output{output},
	}
	message, err := utxo.SpendMessage(body, 0, previous)
	if err != nil {
		t.Fatal(err)
	}
	witness := utxo.Witness{PublicKey: [circl.PublicKeySize]byte(alice.Bytes())}
	if err := circl.SignTo(secret, message, []byte(utxo.SpendContext), false, witness.Signature[:]); err != nil {
		t.Fatal(err)
	}
	raw, err := utxo.EncodeTransaction(utxo.Transaction{Body: body, Witnesses: []utxo.Witness{witness}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
