//go:build devnet_integration && devnet_fault_matrix

package devnet

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	circl "github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const (
	matrixDrain   = 10 * time.Second
	matrixObserve = 60 * time.Second
)

func TestFourValidatorRecoveryMatrix(t *testing.T) {
	binary := os.Getenv("QBTC_TEST_NODE_BINARY")
	if binary != "" {
		if !filepath.IsAbs(binary) {
			t.Fatal("QBTC_TEST_NODE_BINARY must be an absolute path")
		}
		t.Logf("running validator matrix with %s", filepath.Base(binary))
	}
	for i := range 4 {
		t.Run(fmt.Sprintf("offline-%d", i+1), func(t *testing.T) {
			t.Parallel()
			testOneValidatorOffline(t, binary, i)
		})
	}
	for i := range 4 {
		for j := i + 1; j < 4; j++ {
			t.Run(fmt.Sprintf("pair-%d-%d", i+1, j+1), func(t *testing.T) {
				t.Parallel()
				testQuorumLossPair(t, binary, i, j)
			})
		}
	}
}

func startMatrixNetwork(t *testing.T, binary string) (*genesis.Manifest, *Verifier, []*localNode, utxo.Hash, matrixTransfer) {
	t.Helper()
	var manifest *genesis.Manifest
	var validators []*localNode
	if binary == "" {
		manifest, validators = makeNetwork(t)
	} else {
		manifest, _, validators, _ = provisionBinaryValidators(t, binary, nil)
	}
	for _, validator := range validators {
		startMatrixValidator(t, binary, validator)
	}
	for _, validator := range validators {
		waitHeight(t, validator, 5)
	}
	verifier := NewVerifier(manifest)
	raw, _, _, _ := signedDevnetTransfer(t, manifest, testQBTC(t, 10))
	_, txID, baseline := confirmTransfer(t, validators[0], manifest, verifier, raw)
	for _, validator := range validators {
		verifyAnchor(t, validator, verifier, baseline)
	}
	return manifest, verifier, validators, txID, matrixTransfer{raw, baseline}
}

func startMatrixValidator(t *testing.T, binary string, validator *localNode) {
	t.Helper()
	if binary == "" {
		validator.start(t)
		return
	}
	validator.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(validator)...))
}

func testOneValidatorOffline(t *testing.T, binary string, offline int) {
	t.Helper()
	manifest, verifier, validators, funding, baseline := startMatrixNetwork(t, binary)
	validators[offline].stop(t)
	stopped := time.Now()
	active := make([]*localNode, 0, 3)
	for i, validator := range validators {
		if i != offline {
			active = append(active, validator)
		}
	}

	input := utxo.Outpoint{TxID: funding, Index: 1}
	raw := matrixSpend(t, manifest.NetworkID(), input, baseline.state.UTXOs[input], 1, 2, testQBTC(t, 7), testQBTC(t, 1))
	confirmed := confirmMatrixTransfer(t, manifest, verifier, active, baseline.state, raw, testQBTC(t, 1), stopped, 60*time.Second)
	restarted := time.Now()
	startMatrixValidator(t, binary, validators[offline])
	verifyMatrixAgreement(t, manifest, verifier, validators, confirmed)
	if elapsed := time.Since(restarted); elapsed > 120*time.Second {
		t.Fatalf("validator catch-up and authentication took %s", elapsed)
	}
	t.Logf("validator %d restarted and matched the signed state at height %d after %s",
		offline+1, confirmed.Height, time.Since(restarted).Round(time.Millisecond))
	saveMatrixEvidence(t, manifest, validators[0], baseline, matrixTransfer{raw, confirmed})
}

func testQuorumLossPair(t *testing.T, binary string, first, second int) {
	t.Helper()
	manifest, verifier, validators, funding, baseline := startMatrixNetwork(t, binary)
	validators[first].stop(t)
	validators[second].stop(t)
	active := make([]*localNode, 0, 3)
	for i, validator := range validators {
		if i != first && i != second {
			active = append(active, validator)
		}
	}

	bobInput := utxo.Outpoint{TxID: funding}
	pending := matrixSpend(t, manifest.NetworkID(), bobInput, baseline.state.UTXOs[bobInput], 2, 1, testQBTC(t, 2), utxo.Amount{})
	assertMatrixStall(t, verifier, active, pending)
	restored := time.Now()
	startMatrixValidator(t, binary, validators[first])
	active = append(active, validators[first])
	queued := confirmMatrixTransfer(t, manifest, verifier, active, baseline.state, pending, utxo.Amount{}, restored, 120*time.Second)

	input := utxo.Outpoint{TxID: funding, Index: 1}
	raw := matrixSpend(t, manifest.NetworkID(), input, queued.UTXOs[input], 1, 2, testQBTC(t, 3), testQBTC(t, 1))
	confirmed := confirmMatrixTransfer(t, manifest, verifier, active, queued, raw, testQBTC(t, 1), restored, 120*time.Second)
	caughtUp := time.Now()
	startMatrixValidator(t, binary, validators[second])
	verifyMatrixAgreement(t, manifest, verifier, validators, confirmed)
	if elapsed := time.Since(caughtUp); elapsed > 120*time.Second {
		t.Fatalf("fourth validator catch-up and authentication took %s", elapsed)
	}
	t.Logf("validators %d and %d recovered and matched state at height %d after %s",
		first+1, second+1, confirmed.Height, time.Since(caughtUp).Round(time.Millisecond))
	saveMatrixEvidence(t, manifest, validators[0], baseline, matrixTransfer{pending, queued}, matrixTransfer{raw, confirmed})
}

func assertMatrixStall(t *testing.T, verifier *Verifier, nodes []*localNode, pending []byte) {
	t.Helper()
	time.Sleep(matrixDrain)
	_, transport, err := utxo.TransactionIDs(pending)
	if err != nil {
		t.Fatal(err)
	}
	height := func(n *localNode) int64 {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		status, err := n.client.Status(ctx)
		if err != nil {
			t.Fatalf("read survivor status: %v", err)
		}
		return status.SyncInfo.LatestBlockHeight
	}
	baseline := make([]int64, len(nodes))
	for i, n := range nodes {
		h := height(n)
		baseline[i] = h
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		commit, err := n.client.Commit(ctx, &h)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if err := verifier.VerifyCommit(h, &commit.SignedHeader); err != nil {
			t.Fatalf("unauthenticated survivor height %d: %v", h, err)
		}
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	admission, err := nodes[0].client.BroadcastTxSync(ctx, pending)
	cancel()
	if err != nil || admission.Code != 0 || !bytes.Equal(admission.Hash, transport[:]) {
		t.Fatalf("survivor refused the fresh pending transfer: %+v, %v", admission, err)
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		for i, n := range nodes {
			if h := height(n); h != baseline[i] {
				t.Fatalf("survivor height changed from %d to %d during quorum loss", baseline[i], h)
			}
		}
		if time.Since(start) >= matrixObserve {
			break
		}
		select {
		case <-ticker.C:
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	}
	t.Logf("unchanged authenticated survivor heights %v through %s after %s drain; pending transport hash %x",
		baseline, time.Since(start).Round(time.Millisecond), matrixDrain, transport)
}

func matrixSpend(t *testing.T, network utxo.Hash, input utxo.Outpoint, output utxo.Output,
	senderSeed, recipientSeed byte, amount, fee utxo.Amount,
) []byte {
	t.Helper()
	sender, key := circl.NewKeyFromSeed(&[circl.SeedSize]byte{senderSeed})
	recipient, _ := circl.NewKeyFromSeed(&[circl.SeedSize]byte{recipientSeed})
	change := testChange(t, output.Amount, amount, fee)
	if output.OwnerID != utxo.OwnerID([circl.PublicKeySize]byte(sender.Bytes())) ||
		amount.IsZero() || change.IsZero() {
		t.Fatal("test spend requires an owned input and positive recipient and change amounts")
	}
	body := utxo.Body{
		NetworkID: network,
		Inputs:    []utxo.Outpoint{input},
		Outputs: []utxo.Output{
			{Amount: amount, ConditionType: utxo.ConditionMLDSA65, OwnerID: utxo.OwnerID([circl.PublicKeySize]byte(recipient.Bytes()))},
			{Amount: change, ConditionType: output.ConditionType, OwnerID: output.OwnerID},
		},
	}
	message, err := utxo.SpendMessage(body, 0, output)
	if err != nil {
		t.Fatal(err)
	}
	witness := utxo.Witness{PublicKey: [circl.PublicKeySize]byte(sender.Bytes())}
	if err := circl.SignTo(key, message, []byte(utxo.SpendContext), false, witness.Signature[:]); err != nil {
		t.Fatal(err)
	}
	raw, err := utxo.EncodeTransaction(utxo.Transaction{Body: body, Witnesses: []utxo.Witness{witness}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func confirmMatrixTransfer(t *testing.T, manifest *genesis.Manifest, verifier *Verifier, nodes []*localNode,
	prior utxo.Snapshot, raw []byte, fee utxo.Amount, start time.Time, limit time.Duration,
) utxo.Snapshot {
	t.Helper()
	height, id, state := confirmTransfer(t, nodes[0], manifest, verifier, raw)
	tx, err := utxo.DecodeTransaction(raw)
	if err != nil {
		t.Fatal(err)
	}
	expected := maps.Clone(prior.UTXOs)
	delete(expected, tx.Inputs[0])
	for i, output := range tx.Outputs {
		expected[utxo.Outpoint{TxID: id, Index: uint32(i)}] = output
	}
	fees, err := prior.BurnedFees.Add(fee)
	if err != nil || state.Height <= prior.Height || state.BurnedFees != fees || !maps.Equal(state.UTXOs, expected) {
		t.Fatal("authenticated execution changed the wrong inputs, outputs, or burned fee total")
	}
	for _, n := range nodes {
		checkState(t, waitState(t, n, height), state)
	}
	durable := time.Since(start)
	if durable > limit {
		t.Fatalf("transfer %x exceeded the %s durable execution deadline after %s", id, limit, durable)
	}
	for _, n := range nodes {
		verifyAnchor(t, n, verifier, state)
	}
	t.Logf("network %x, exact transport hash %x, body ID %x, height %d, block hash %x, AppHash %x, burned fees %s, durable within %s, successor checks completed after %s",
		manifest.NetworkID(), types.Tx(raw).Hash(), id, height, state.LastBlockHash, state.AppHash, state.BurnedFees,
		durable.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
	return state
}

func verifyMatrixAgreement(t *testing.T, manifest *genesis.Manifest, verifier *Verifier, validators []*localNode, state utxo.Snapshot) {
	t.Helper()
	height := int64(state.Height)
	var resultsHash []byte
	for _, validator := range validators {
		verifyAnchor(t, validator, verifier, state)
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		report, err := Replay(ctx, validator.client, manifest, filepath.Join(t.TempDir(), "matrix-replay.db"), height)
		cancel()
		if err != nil || report.State.AppHash != state.AppHash || report.State.LastBlockHash != state.LastBlockHash ||
			report.State.BurnedFees != state.BurnedFees || !maps.Equal(report.State.UTXOs, state.UTXOs) {
			t.Fatalf("validator %s differs at agreed height %d: %v", filepath.Base(validator.home), height, err)
		}
		if resultsHash != nil && !bytes.Equal(report.ResultsHash, resultsHash) {
			t.Fatalf("validator %s differs on results hash at agreed height %d", filepath.Base(validator.home), height)
		}
		resultsHash = report.ResultsHash
		checkState(t, waitState(t, validator, height), state)
		t.Logf("validator %s confirmed block %x, AppHash %x, and result hash %x at height %d",
			filepath.Base(validator.home), report.State.LastBlockHash, report.State.AppHash, report.ResultsHash, height)
	}
}
