//go:build devnet_integration

package devnet

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
)

func TestPackagedHardKillRecovery(t *testing.T) {
	binary := os.Getenv("QBTC_TEST_NODE_BINARY")
	if binary == "" {
		binary = buildNodeBinary(t)
	} else if !filepath.IsAbs(binary) {
		t.Fatal("QBTC_TEST_NODE_BINARY must be an absolute path")
	}
	manifest, _, nodes, entries := provisionBinaryValidators(t, binary, nil)
	verifier := NewVerifier(manifest)
	for _, n := range nodes {
		n.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(n)...))
	}
	peer := nodes[0]
	waitHeight(t, peer, 4)
	raw, _, payment, change := signedDevnetTransfer(t, manifest, testQBTC(t, 10))
	height, txID, first := confirmTransfer(t, peer, manifest, verifier, raw)
	changeOutpoint := utxo.Outpoint{TxID: txID, Index: 1}
	firstOutputs := map[utxo.Outpoint]utxo.Output{{TxID: txID}: payment, changeOutpoint: change}

	checkTransfer := func(n *localNode, raw []byte, expected utxo.Snapshot, outputs map[utxo.Outpoint]utxo.Output, fees utxo.Amount) []byte {
		t.Helper()
		verifyAnchor(t, n, verifier, expected)
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		report, err := Replay(ctx, n.client, manifest, filepath.Join(t.TempDir(), "replay.db"), int64(expected.Height))
		if err != nil {
			t.Fatal(err)
		}
		if report.State.State != expected.State || report.State.BurnedFees != fees ||
			report.State.GenesisSupply != testQBTC(t, 100) || !maps.Equal(report.State.UTXOs, outputs) ||
			len(report.Transactions) != 1 || !bytes.Equal(report.Transactions[0], raw) {
			t.Fatalf("%s: replay differs from transfer and fee expectations at height %d", filepath.Base(n.home), expected.Height)
		}
		checkState(t, waitState(t, n, int64(expected.Height)), report.State)
		return report.ResultsHash
	}

	for _, n := range nodes {
		verifyAnchor(t, n, verifier, first)
	}
	firstResultsHash := checkTransfer(peer, raw, first, firstOutputs, testQBTC(t, 1))

	// Signal all children before waiting for any process to exit.
	for _, n := range nodes {
		if err := n.cmd.Process.Kill(); err != nil {
			t.Errorf("kill %s: %v", filepath.Base(n.home), err)
		}
	}
	for _, n := range nodes {
		select {
		case err := <-n.done:
			n.cmd = nil // Process has been reaped. Cleanup must not wait on it again.
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Errorf("%s did not exit due to SIGKILL: %v", filepath.Base(n.home), err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("wait for SIGKILL of %s timed out", filepath.Base(n.home))
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	for _, n := range nodes {
		n.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(n)...))
	}
	for i, n := range nodes {
		if got := checkTransfer(n, raw, first, firstOutputs, testQBTC(t, 1)); !bytes.Equal(got, firstResultsHash) {
			t.Fatalf("%s returned a different results hash after restart", filepath.Base(n.home))
		}
		requireRejectedSpend(t, n, raw, utxo.ErrOutpoint)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		status, err := n.client.Status(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if status.NodeInfo.ID() != n.nodeID || status.ValidatorInfo.VotingPower != 1 ||
			!bytes.Equal(status.ValidatorInfo.Address, signerAddress(t, manifest, entries[i])) {
			t.Fatalf("%s changed its P2P or validator identity", filepath.Base(n.home))
		}
	}
	t.Logf("all four validators retained transfer at height %d after SIGKILL: block %x AppHash %x results %x sender %s recipient %s burned %s",
		height, first.LastBlockHash, first.AppHash, firstResultsHash, change.Amount, payment.Amount, first.BurnedFees)

	nextRaw := signDevnetChangeSpend(t, manifest, changeOutpoint, change)
	nextHeight, nextID, second := confirmTransfer(t, peer, manifest, verifier, nextRaw)
	nextChange := change
	nextChange.Amount = testChange(t, change.Amount, utxo.Amount{}, testQBTC(t, 1))
	secondOutputs := map[utxo.Outpoint]utxo.Output{{TxID: txID}: payment, {TxID: nextID}: nextChange}
	resultHash := checkTransfer(peer, nextRaw, second, secondOutputs, testQBTC(t, 2))
	for _, n := range nodes[1:] {
		if got := checkTransfer(n, nextRaw, second, secondOutputs, testQBTC(t, 2)); !bytes.Equal(got, resultHash) {
			t.Fatalf("%s returned a different results hash for the post-restart spend", filepath.Base(n.home))
		}
	}
	for _, entry := range entries {
		waitForValidatorVote(t, peer, verifier, signerAddress(t, manifest, entry), nextHeight)
	}
	t.Logf("all four validators authenticated the change spend at height %d: block %x AppHash %x results %x sender %s recipient %s burned %s",
		nextHeight, second.LastBlockHash, second.AppHash, resultHash, nextChange.Amount, payment.Amount, second.BurnedFees)
}
