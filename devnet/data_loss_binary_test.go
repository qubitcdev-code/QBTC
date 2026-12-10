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
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/privval"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestPackagedValidatorDataLossRecovery(t *testing.T) {
	binary := os.Getenv("QBTC_TEST_NODE_BINARY")
	if binary == "" {
		binary = buildNodeBinary(t)
	} else if !filepath.IsAbs(binary) {
		t.Fatal("QBTC_TEST_NODE_BINARY must be an absolute path")
	}
	manifest, manifestFile, nodes, entries := provisionBinaryValidators(t, binary, nil)
	verifier := NewVerifier(manifest)
	for _, node := range nodes {
		node.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(node)...))
	}
	reference, original := nodes[0], nodes[3]
	waitHeight(t, reference, 4)

	raw, _, payment, change := signedDevnetTransfer(t, manifest, testQBTC(t, 10))
	fundingHeight, fundingID, funding := confirmTransfer(t, reference, manifest, verifier, raw)
	verifyAnchor(t, original, verifier, funding)
	original.stop(t)
	if t.Failed() {
		t.FailNow()
	}
	stateFile := filepath.Join("validator", "state.json")
	savedState, err := os.ReadFile(filepath.Join(original.home, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	var position privval.FilePVLastSignState
	if err := cmtjson.Unmarshal(savedState, &position); err != nil || position.Height < 1 || len(position.Signature) == 0 {
		t.Fatalf("original validator did not retain a signed position: %v", err)
	}
	address := signerAddress(t, manifest, entries[3])

	// Wait for a block beyond the original signing position before sending the recovery checkpoint transfer.
	waitHeight(t, reference, position.Height+1)
	missed := signDevnetChangeSpend(t, manifest, utxo.Outpoint{TxID: fundingID, Index: 1}, change)
	missedHeight, missedID, checkpoint := confirmTransfer(t, reference, manifest, verifier, missed)
	_, results := committedTransfer(t, reference, missed, checkpoint)
	checkpointHash, err := ResultCommitment(1, results)
	if err != nil {
		t.Fatal(err)
	}

	replacement := &localNode{home: t.TempDir(), settings: original.settings, nodeID: original.nodeID, client: original.client}
	t.Cleanup(func() { replacement.stop(t) })
	copyPrivateFile := func(path string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(original.home, path))
		if err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(replacement.home, path)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, data, 0600); err != nil {
			t.Fatal(err)
		}
	}

	// A new home receives only the agreed engine genesis and original P2P identity.
	copyPrivateFile(filepath.Join("config", "genesis.json"))
	copyPrivateFile(filepath.Join("config", "node_key.json"))
	replacement.startCommand(t, exec.Command(binary, "start", "--allow-duplicate-ip", "--home", replacement.home,
		"--peers", replacement.settings.Peers, "--rpc-listen", replacement.settings.RPC, "--p2p-listen", replacement.settings.P2P))
	verifyAnchor(t, replacement, verifier, checkpoint)
	verifyObserverCommand(t, binary, replacement, manifestFile, missed, checkpoint, checkpointHash)
	if id := checkObserver(t, replacement, manifest, checkpoint, testQBTC(t, 2)); id != original.nodeID {
		t.Fatal("replacement changed its P2P identity during catch-up")
	}
	replacement.stop(t)
	if t.Failed() {
		t.FailNow()
	}
	if _, err := os.Stat(filepath.Join(replacement.home, "validator")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("observer created signer files while replaying from genesis: %v", err)
	}
	_, missedHash, err := utxo.TransactionIDs(missed)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("from genesis authenticated transfer %x at height %d past saved signing height %d: block %x AppHash %x results %x burned %s",
		missedHash, missedHeight, position.Height, checkpoint.LastBlockHash, checkpoint.AppHash, checkpointHash, checkpoint.BurnedFees)

	copyPrivateFile(filepath.Join("validator", "key.json"))
	copyPrivateFile(stateFile)
	replacement.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(replacement)...))
	rejoined := waitForValidatorVote(t, reference, verifier, address, missedHeight+1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	status, err := replacement.client.Status(ctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if status.NodeInfo.ID() != original.nodeID || status.ValidatorInfo.VotingPower != 1 ||
		!bytes.Equal(status.ValidatorInfo.Address, address) {
		t.Fatal("replacement did not resume with the original identities")
	}

	// A spend admitted after a different validator goes offline requires the restored signer.
	nodes[2].stop(t)
	waitHeight(t, reference, rejoined+1)
	nextOutpoint := utxo.Outpoint{TxID: missedID}
	next := signDevnetChangeSpend(t, manifest, nextOutpoint, checkpoint.UTXOs[nextOutpoint])
	height, txID, recovered := confirmTransfer(t, reference, manifest, verifier, next)
	if voteHeight := waitForValidatorVote(t, reference, verifier, address, height); voteHeight != height {
		t.Fatalf("replacement did not sign the spend block at height %d", height)
	}
	if voteHeight := waitForValidatorVote(t, reference, verifier, address, height+1); voteHeight != height+1 {
		t.Fatalf("replacement did not sign the spend successor at height %d", height+1)
	}

	expectedChange := change
	expectedChange.Amount = testChange(t, change.Amount, utxo.Amount{}, testQBTC(t, 2))
	outputs := map[utxo.Outpoint]utxo.Output{{TxID: fundingID}: payment, {TxID: txID}: expectedChange}
	if recovered.GenesisSupply != testQBTC(t, 100) || recovered.BurnedFees != testQBTC(t, 3) || !maps.Equal(recovered.UTXOs, outputs) {
		t.Fatal("post-recovery UTXOs or fees do not reconcile to genesis")
	}
	nodes[2].startCommand(t, exec.Command(binary, binaryValidatorStartArgs(nodes[2])...))
	var resultsHash []byte
	for _, node := range []*localNode{nodes[0], nodes[1], nodes[2], replacement} {
		verifyAnchor(t, node, verifier, recovered)
		checkState(t, waitState(t, node, height), recovered)
		_, results := committedTransfer(t, node, next, recovered)
		digest, err := ResultCommitment(1, results)
		if err != nil {
			t.Fatal(err)
		}
		if resultsHash != nil && !bytes.Equal(resultsHash, digest) {
			t.Fatal("nodes reported different results hashes at the recovered height")
		}
		resultsHash = digest
	}
	unchanged, err := os.ReadFile(filepath.Join(original.home, stateFile))
	if err != nil || !bytes.Equal(savedState, unchanged) {
		t.Fatalf("offline original signing state changed: %v", err)
	}
	_, transportHash, err := utxo.TransactionIDs(next)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("funding height %d, restored signer %x rejoined at %d, four validators verified spend %x and successor at %d/%d: block %x AppHash %x results %x sender %s recipient %s burned %s",
		fundingHeight, address, rejoined, transportHash, height, height+1, recovered.LastBlockHash, recovered.AppHash, resultsHash,
		expectedChange.Amount, payment.Amount, recovered.BurnedFees)
}
