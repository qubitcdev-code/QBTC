//go:build devnet_integration

package devnet

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cometbft/cometbft/mempool"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
)

func TestTransferBinaryNetwork(t *testing.T) {
	binary := os.Getenv("QBTC_TEST_NODE_BINARY")
	if binary == "" {
		binary = buildNodeBinary(t)
	} else if !filepath.IsAbs(binary) {
		t.Fatal("QBTC_TEST_NODE_BINARY must be an absolute path")
	}
	dir := t.TempDir()
	senderKey := filepath.Join(dir, "sender.key")
	recipientKey := filepath.Join(dir, "recipient.key")
	var sender, recipient struct {
		OwnerID string `json:"owner_id"`
	}
	readNodeCommand(t, binary, &sender, "wallet-init", "--wallet", senderKey)
	readNodeCommand(t, binary, &recipient, "wallet-init", "--wallet", recipientKey)
	if sender.OwnerID == recipient.OwnerID || len(sender.OwnerID) != 64 || len(recipient.OwnerID) != 64 {
		t.Fatal("expected two separate wallet identities")
	}

	manifest, path, nodes, entries := provisionBinaryValidators(t, binary, []binaryAllocation{
		{Amount: testQBTC(t, 100).String(), ConditionType: utxo.ConditionMLDSA65, OwnerID: sender.OwnerID},
	})
	for _, n := range nodes {
		n.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(n)...))
	}
	peer := nodes[0]
	waitHeight(t, peer, 4)
	rpc := "http://" + peer.settings.RPC

	type receipt struct {
		Height          uint64                 `json:"execution_height"`
		InputHeight     uint64                 `json:"verified_input_height"`
		BurnedFees      string                 `json:"burned_fees"`
		BlockHash       string                 `json:"block_hash"`
		AppHash         string                 `json:"app_hash"`
		ResultsHash     string                 `json:"results_hash"`
		TransactionID   string                 `json:"transaction_id"`
		TransactionHash string                 `json:"transaction_hash"`
		Unspent         []abciapp.OutputRecord `json:"unspent_outputs"`
	}
	var funding receipt
	readNodeCommand(t, binary, &funding, "verify", "--manifest", path, "--rpc", rpc, "--height", "2", "--owner-id", sender.OwnerID)
	genesisID := utxo.GenesisTxID(manifest.NetworkID())
	if len(funding.Unspent) != 1 || funding.Unspent[0].TxID != hex.EncodeToString(genesisID[:]) ||
		funding.Unspent[0].Index != 0 || funding.Unspent[0].Amount != "100000000000000000000" {
		t.Fatalf("unexpected verified funding: %+v", funding.Unspent)
	}

	outpoint := funding.Unspent[0].TxID + ":0"
	sendArgs := func(manifestPath, wallet, input, sendUnits, feeUnits string) []string {
		return []string{"send", "--manifest", manifestPath, "--rpc", rpc, "--wallet", wallet, "--input", input,
			"--to", recipient.OwnerID, "--amount", sendUnits, "--fee", feeUnits}
	}
	reject := func(notice string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()
		raw, err := exec.CommandContext(ctx, binary, args...).CombinedOutput()
		if err == nil || !strings.Contains(string(raw), notice) {
			t.Fatalf("expected error %q, got %v\n%s", notice, err, raw)
		}
	}
	reject("chain does not match", sendArgs("../genesis/testdata/devnet-v2.json", senderKey, outpoint, "25000000000000000000", "1000000000000000000")...)
	reject("not controlled", sendArgs(path, recipientKey, outpoint, "25000000000000000000", "1000000000000000000")...)
	reject("unknown or already spent", sendArgs(path, senderKey, funding.Unspent[0].TxID+":9", "25000000000000000000", "1000000000000000000")...)
	reject("--amount must be positive", sendArgs(path, senderKey, outpoint, "0", "1000000000000000000")...)
	reject("--fee requires", sendArgs(path, senderKey, outpoint, "25000000000000000000", "-1")...)
	reject("cannot fund", sendArgs(path, senderKey, outpoint, "100000000000000000000", "1")...)

	var sent receipt
	args := sendArgs(path, senderKey, outpoint, "25000000000000000000", "1000000000000000000")
	readNodeCommand(t, binary, &sent, args...)
	transport, err := hex.DecodeString(sent.TransactionHash)
	if err != nil || len(transport) != 32 || len(sent.TransactionID) != 64 {
		t.Fatalf("invalid broadcast receipt: %+v", sent)
	}
	var inclusion *ctypes.ResultTx
	wait(t, peer, "include binary transfer", 30*time.Second, func(ctx context.Context) error {
		inclusion, err = peer.client.Tx(ctx, transport, true)
		return err
	})
	height := inclusion.Height
	waitHeight(t, peer, height+1)
	if !bytes.Equal(inclusion.Hash, transport) {
		t.Fatal("the indexed hash does not match the CLI receipt")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	admission, err := peer.client.BroadcastTxSync(ctx, inclusion.Tx)
	cancel()
	switch {
	case err != nil && !strings.Contains(err.Error(), mempool.ErrTxInCache.Error()):
		t.Fatalf("unexpected duplicate broadcast error: %v", err)
	case err == nil && admission.Code == 0:
		t.Fatal("the validator admitted a duplicate of the committed transaction")
	}
	reject("unknown or already spent", args...)
	statusCtx, cancelStatus := context.WithTimeout(t.Context(), 10*time.Second)
	status, err := peer.client.Status(statusCtx)
	cancelStatus()
	if err != nil {
		t.Fatal(err)
	}
	afterHeight := status.SyncInfo.LatestBlockHeight + 1

	observer := newObserver(t, manifest, peer)
	observer.startCommand(t, exec.Command(binary, "start", "--home", observer.home, "--peers", observer.settings.Peers,
		"--rpc-listen", observer.settings.RPC, "--p2p-listen", observer.settings.P2P))
	waitHeight(t, observer, afterHeight+1)
	wait(t, observer, "index binary transfer", 25*time.Second, func(ctx context.Context) error {
		_, err := observer.client.Tx(ctx, transport, false)
		return err
	})

	verifyArgs := []string{"verify", "--manifest", path, "--rpc", "http://" + observer.settings.RPC,
		"--tx-hash", sent.TransactionHash}
	var paid, change receipt
	readNodeCommand(t, binary, &paid, append(verifyArgs, "--owner-id", recipient.OwnerID)...)
	readNodeCommand(t, binary, &change, append(verifyArgs, "--owner-id", sender.OwnerID)...)
	if paid.Height != uint64(height) || paid.Height != change.Height || paid.TransactionID != sent.TransactionID ||
		paid.TransactionHash != sent.TransactionHash || paid.AppHash != change.AppHash || paid.ResultsHash != change.ResultsHash ||
		len(paid.AppHash) != 64 || len(paid.ResultsHash) != 64 || paid.BurnedFees != "1000000000000000000" || change.BurnedFees != paid.BurnedFees {
		t.Fatalf("unexpected authenticated receipts: %+v, %+v", paid, change)
	}
	expectedRecipient := abciapp.OutputRecord{TxID: sent.TransactionID, Index: 0, Amount: "25000000000000000000",
		ConditionType: utxo.ConditionMLDSA65, OwnerID: recipient.OwnerID}
	expectedChange := abciapp.OutputRecord{TxID: sent.TransactionID, Index: 1, Amount: "74000000000000000000",
		ConditionType: utxo.ConditionMLDSA65, OwnerID: sender.OwnerID}
	if len(paid.Unspent) != 1 || paid.Unspent[0] != expectedRecipient ||
		len(change.Unspent) != 1 || change.Unspent[0] != expectedChange {
		t.Fatalf("unexpected verified recipient/change outputs: %+v, %+v", paid.Unspent, change.Unspent)
	}
	var after receipt
	readNodeCommand(t, binary, &after, "verify", "--manifest", path, "--rpc", "http://"+observer.settings.RPC,
		"--height", strconv.FormatInt(afterHeight, 10), "--owner-id", sender.OwnerID)
	if after.BurnedFees != paid.BurnedFees || len(after.Unspent) != 1 || after.Unspent[0] != expectedChange {
		t.Fatalf("duplicate submission affected later state: %+v", after)
	}
	reject("was not committed", append(verifyArgs, "--height", strconv.FormatInt(height+1, 10))...)
	collectTransferEvidence(t, binary, path, rpc, "http://"+observer.settings.RPC,
		height, sent, paid.TransactionID, paid.AppHash, paid.ResultsHash, sender.OwnerID, recipient.OwnerID,
		funding.Unspent, []abciapp.OutputRecord{expectedRecipient, expectedChange}, "1000000000000000000")

	exported := waitState(t, observer, afterHeight)
	if len(exported.UTXOs) != 2 || !slices.Contains(exported.UTXOs, expectedRecipient) ||
		!slices.Contains(exported.UTXOs, expectedChange) || exported.BurnedFees != paid.BurnedFees {
		t.Fatal("observer snapshot does not contain the expected recipient and change")
	}
	exportHeight := int64(exported.ExecutionHeight)
	waitHeight(t, observer, exportHeight+1)
	exportPath := filepath.Join(dir, "snapshot.json")
	writeSnapshot := func(snapshot abciapp.StateSnapshot) {
		t.Helper()
		raw, err := json.Marshal(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exportPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	snapshotArgs := []string{"verify-snapshot", "--manifest", path, "--rpc", "http://" + observer.settings.RPC, "--snapshot", exportPath}
	networkID := manifest.NetworkID()
	writeSnapshot(abciapp.StateSnapshot{
		NetworkID: hex.EncodeToString(networkID[:]), ExecutionHeight: paid.Height, AppHash: paid.AppHash,
		GenesisSupply: funding.Unspent[0].Amount, BurnedFees: paid.BurnedFees,
		UTXOs: []abciapp.OutputRecord{expectedRecipient, expectedChange},
	})
	var confirmedSnapshot receipt
	readNodeCommand(t, binary, &confirmedSnapshot, snapshotArgs...)
	if confirmedSnapshot.Height != paid.Height || confirmedSnapshot.AppHash != paid.AppHash ||
		confirmedSnapshot.ResultsHash != paid.ResultsHash || confirmedSnapshot.BurnedFees != paid.BurnedFees {
		t.Fatalf("full snapshot does not authenticate the transfer-height state and result: %+v", confirmedSnapshot)
	}

	writeSnapshot(exported)
	var authenticated, replayed receipt
	readNodeCommand(t, binary, &authenticated, snapshotArgs...)
	readNodeCommand(t, binary, &replayed, "verify", "--manifest", path, "--rpc", rpc,
		"--height", strconv.FormatInt(exportHeight, 10))
	if authenticated.Height != exported.ExecutionHeight || authenticated.Height != replayed.Height ||
		authenticated.AppHash != exported.AppHash || authenticated.AppHash != replayed.AppHash ||
		authenticated.ResultsHash != replayed.ResultsHash || authenticated.BurnedFees != replayed.BurnedFees {
		t.Fatalf("authenticated complete snapshot differs from independent replay: %+v, %+v", authenticated, replayed)
	}
	altered := exported
	altered.UTXOs = slices.Clone(exported.UTXOs)
	altered.UTXOs[0].OwnerID = strings.Repeat("f", 64)
	writeSnapshot(altered)
	reject("snapshot AppHash does not match", snapshotArgs...)
	minimumArgs := append(sendArgs(path, senderKey, sent.TransactionID+":1", "1", "2"), "--snapshot", exportPath)
	reject("snapshot AppHash does not match", minimumArgs...)

	// The signed genesis funding output is valid at the saved execution height.
	// A different spend of it must fail admission now that it has been spent.
	writeSnapshot(abciapp.StateSnapshot{
		NetworkID: hex.EncodeToString(networkID[:]), ExecutionHeight: funding.Height, AppHash: funding.AppHash,
		GenesisSupply: funding.Unspent[0].Amount, BurnedFees: funding.BurnedFees, UTXOs: funding.Unspent,
	})
	reject("RPC rejected transaction", append(sendArgs(path, senderKey, outpoint, "1", "2"), "--snapshot", exportPath)...)

	writeSnapshot(exported)
	reject("unknown or already spent at verified height",
		append(sendArgs(path, senderKey, sent.TransactionID+":9", "1", "2"), "--snapshot", exportPath)...)
	t.Logf("complete snapshot and replay agreed at execution height %d, AppHash %s, result hash %s",
		authenticated.Height, authenticated.AppHash, authenticated.ResultsHash)
	t.Logf("verified transfer %s at height %d with AppHash %s, result hash %s and a single fee burn of %s atomic units",
		paid.TransactionHash, paid.Height, paid.AppHash, paid.ResultsHash, paid.BurnedFees)

	// Spend one atomic unit while a validator is offline. The observer checks
	// the original wide output and the new state independently from genesis.
	restarting := nodes[len(nodes)-1]
	restarting.stop(t)
	var minimum receipt
	readNodeCommand(t, binary, &minimum, minimumArgs...)
	if minimum.InputHeight != exported.ExecutionHeight {
		t.Fatalf("snapshot-funded transfer recorded input height %d, want %d", minimum.InputHeight, exported.ExecutionHeight)
	}
	minimumHash, err := hex.DecodeString(minimum.TransactionHash)
	if err != nil || len(minimumHash) != len(utxo.Hash{}) {
		t.Fatalf("invalid minimum transfer receipt: %+v", minimum)
	}
	wait(t, observer, "index one-atomic-unit transfer", 30*time.Second, func(ctx context.Context) error {
		inclusion, err = observer.client.Tx(ctx, minimumHash, true)
		return err
	})
	minimumHeight := inclusion.Height
	waitHeight(t, observer, minimumHeight+1)
	var minimumPaid receipt
	readNodeCommand(t, binary, &minimumPaid, "verify", "--manifest", path, "--rpc", "http://"+observer.settings.RPC,
		"--height", strconv.FormatInt(minimumHeight, 10), "--owner-id", recipient.OwnerID, "--tx-hash", minimum.TransactionHash)
	minimumOutput := abciapp.OutputRecord{TxID: minimum.TransactionID, Index: 0, Amount: "1",
		ConditionType: utxo.ConditionMLDSA65, OwnerID: recipient.OwnerID}
	if minimumPaid.TransactionID != minimum.TransactionID || minimumPaid.TransactionHash != minimum.TransactionHash ||
		minimumPaid.Height != uint64(minimumHeight) || minimumPaid.BurnedFees != "1000000000000000002" ||
		len(minimumPaid.Unspent) != 2 || !slices.Contains(minimumPaid.Unspent, expectedRecipient) ||
		!slices.Contains(minimumPaid.Unspent, minimumOutput) {
		t.Fatalf("unexpected observer receipt for minimum transfer: %+v", minimumPaid)
	}
	t.Logf("minimum transfer %s finalized with three live validators at height %d, AppHash %s, results hash %s",
		minimum.TransactionHash, minimumHeight, minimumPaid.AppHash, minimumPaid.ResultsHash)

	restarting.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(restarting)...))
	allNodes := append(slices.Clone(nodes), observer)
	var expected utxo.Snapshot
	for i, n := range allNodes {
		waitHeight(t, n, minimumHeight+1)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		report, err := Replay(ctx, n.client, manifest, filepath.Join(t.TempDir(), "v2-replay.db"), minimumHeight)
		cancel()
		if err != nil {
			t.Fatalf("replay %s: %v", n.home, err)
		}
		state := report.State
		if state.Height != uint64(minimumHeight) || hex.EncodeToString(state.AppHash[:]) != minimumPaid.AppHash ||
			hex.EncodeToString(report.ResultsHash) != minimumPaid.ResultsHash ||
			state.GenesisSupply.String() != "100000000000000000000" || state.BurnedFees.String() != "1000000000000000002" {
			t.Fatalf("node %s disagrees at the minimum transfer height: %+v", n.home, state.State)
		}
		if i == 0 {
			expected = state
		}
		if state.State != expected.State || !maps.Equal(state.UTXOs, expected.UTXOs) {
			t.Fatalf("node %s disagrees on the authenticated output set", n.home)
		}
		checkState(t, waitState(t, n, minimumHeight), expected)
	}
	rejoinedHeight := waitForValidatorVote(t, peer, NewVerifier(manifest),
		signerAddress(t, manifest, entries[len(entries)-1]), minimumHeight+1)
	var senderBalance, recipientBalance utxo.Amount
	for _, output := range expected.UTXOs {
		switch encoded := fmt.Sprintf("%x", output.OwnerID); encoded {
		case sender.OwnerID:
			senderBalance, err = senderBalance.Add(output.Amount)
		case recipient.OwnerID:
			recipientBalance, err = recipientBalance.Add(output.Amount)
		default:
			t.Fatalf("unexpected owner %s", encoded)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(expected.UTXOs) != 3 || senderBalance.String() != "73999999999999999997" ||
		recipientBalance.String() != "25000000000000000001" {
		t.Fatalf("unexpected final output set: sender %s, recipient %s", senderBalance, recipientBalance)
	}
	t.Logf("wire v2: four validators and observer agreed at height %d on AppHash %x, results hash %s, %d UTXOs, sender %s, recipient %s and total burned fees %s atomic units; restarted validator voted at height %d",
		minimumHeight, expected.AppHash, minimumPaid.ResultsHash, len(expected.UTXOs), senderBalance, recipientBalance, expected.BurnedFees, rejoinedHeight)

	// Neither output can cover the amount plus fee on its own.
	combinedArguments := []string{"send", "--manifest", path, "--rpc", rpc, "--wallet", recipientKey,
		"--to", sender.OwnerID, "--amount", expectedRecipient.Amount, "--fee", "1"}
	firstInput, secondInput := strings.ToUpper(minimum.TransactionID)+":00", sent.TransactionID+":0"
	reject("cannot fund", append(slices.Clone(combinedArguments), "--input", secondInput)...)
	reject("not controlled", append(slices.Clone(combinedArguments),
		"--input", firstInput, "--input", minimum.TransactionID+":1")...)
	// Preview from the observer without a wallet. The actual spend below uses
	// the opposite input order to exercise explicit input selection.
	var preview map[string]json.RawMessage
	readNodeCommand(t, binary, &preview, "preview", "--manifest", path, "--rpc", "http://"+observer.settings.RPC,
		"--height", strconv.FormatInt(minimumHeight, 10), "--owner-id", recipient.OwnerID,
		"--to", sender.OwnerID, "--amount", expectedRecipient.Amount, "--fee", "1")
	wantPreview := map[string]any{
		"chain_id": manifest.ChainID(), "execution_height": minimumHeight, "app_hash": minimumPaid.AppHash,
		"owner_id": recipient.OwnerID, "to": sender.OwnerID,
		"inputs":        []string{sent.TransactionID + ":0", minimum.TransactionID + ":0"},
		"amount_atomic": expectedRecipient.Amount, "amount_qbtc": "25",
		"fee_atomic": "1", "fee_qbtc": "0.000000000000000001",
		"cost_atomic": "25000000000000000001", "cost_qbtc": "25.000000000000000001",
		"input_total_atomic": recipientBalance.String(), "input_total_qbtc": "25.000000000000000001",
		"change_atomic": "0", "change_qbtc": "0",
	}
	if len(preview) != len(wantPreview) {
		t.Fatalf("preview returned %d fields, want %d", len(preview), len(wantPreview))
	}
	for field, value := range wantPreview {
		want, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(preview[field], want) {
			t.Fatalf("preview %s = %s, want %s", field, preview[field], want)
		}
	}
	var single struct {
		Inputs []string `json:"inputs"`
		Change string   `json:"change_atomic"`
		QBTC   string   `json:"change_qbtc"`
		Fee    string   `json:"fee_atomic"`
	}
	readNodeCommand(t, binary, &single, "preview", "--manifest", path, "--rpc", "http://"+observer.settings.RPC,
		"--height", strconv.FormatInt(minimumHeight, 10), "--owner-id", recipient.OwnerID,
		"--to", sender.OwnerID, "--amount", "2", "--fee", "0")
	if !slices.Equal(single.Inputs, []string{sent.TransactionID + ":0"}) || single.Fee != "0" ||
		single.Change != "24999999999999999998" || single.QBTC != "24.999999999999999998" {
		t.Fatalf("unexpected single-input preview: %+v", single)
	}
	combinedArguments = append(combinedArguments, "--input", firstInput, "--input", secondInput)
	var combined receipt
	readNodeCommand(t, binary, &combined, combinedArguments...)
	combinedHash, err := hex.DecodeString(combined.TransactionHash)
	if err != nil || len(combinedHash) != len(utxo.Hash{}) {
		t.Fatalf("invalid multi-input receipt: %+v", combined)
	}
	wait(t, observer, "index multi-input transfer", 30*time.Second, func(ctx context.Context) error {
		inclusion, err = observer.client.Tx(ctx, combinedHash, true)
		return err
	})
	combinedHeight := inclusion.Height
	combinedOutput := abciapp.OutputRecord{TxID: combined.TransactionID, Amount: expectedRecipient.Amount,
		ConditionType: utxo.ConditionMLDSA65, OwnerID: sender.OwnerID}
	originalChange := abciapp.OutputRecord{TxID: minimum.TransactionID, Index: 1, Amount: senderBalance.String(),
		ConditionType: utxo.ConditionMLDSA65, OwnerID: sender.OwnerID}
	var combinedProof receipt
	for i, n := range allNodes {
		waitHeight(t, n, combinedHeight+1)
		var current receipt
		readNodeCommand(t, binary, &current, "verify", "--manifest", path, "--rpc", "http://"+n.settings.RPC,
			"--height", strconv.FormatInt(combinedHeight, 10), "--tx-hash", combined.TransactionHash, "--owner-id", sender.OwnerID)
		if i == 0 {
			combinedProof = current
		}
		if current.Height != uint64(combinedHeight) || current.TransactionID != combined.TransactionID ||
			current.AppHash != combinedProof.AppHash || current.ResultsHash != combinedProof.ResultsHash ||
			current.BurnedFees != "1000000000000000003" || len(current.Unspent) != 2 ||
			!slices.Contains(current.Unspent, originalChange) || !slices.Contains(current.Unspent, combinedOutput) {
			t.Fatalf("node %s disagrees on the combined spend: %+v", n.home, current)
		}
	}
	collectTransferEvidence(t, binary, path, rpc, "http://"+observer.settings.RPC,
		combinedHeight, combined, combined.TransactionID, combinedProof.AppHash, combinedProof.ResultsHash, recipient.OwnerID, sender.OwnerID,
		[]abciapp.OutputRecord{minimumOutput, expectedRecipient}, []abciapp.OutputRecord{combinedOutput}, "1")
	reject("unknown or already spent", combinedArguments...)
	// Both original outputs are now spent. Recover them from the transaction
	// history, using an index hint for the first payment and an explicit
	// height for the exact spend with the smaller input first.
	receiptOutput := func(output abciapp.OutputRecord, qbtc string) map[string]any {
		return map[string]any{
			"tx_id": output.TxID, "index": output.Index, "owner_id": output.OwnerID,
			"amount_atomic": output.Amount, "amount_qbtc": qbtc,
		}
	}
	payments := []struct {
		proof                                                                receipt
		explicitHeight                                                       bool
		inputs, outputs                                                      []map[string]any
		inputAtomic, inputQBTC, outputAtomic, outputQBTC, feeAtomic, feeQBTC string
	}{
		{
			proof:       paid,
			inputs:      []map[string]any{receiptOutput(funding.Unspent[0], "100")},
			outputs:     []map[string]any{receiptOutput(expectedRecipient, "25"), receiptOutput(expectedChange, "74")},
			inputAtomic: "100000000000000000000", inputQBTC: "100",
			outputAtomic: "99000000000000000000", outputQBTC: "99",
			feeAtomic: "1000000000000000000", feeQBTC: "1",
		},
		{
			proof: minimumPaid, explicitHeight: true,
			inputs:      []map[string]any{receiptOutput(expectedChange, "74")},
			outputs:     []map[string]any{receiptOutput(minimumOutput, "0.000000000000000001"), receiptOutput(originalChange, "73.999999999999999997")},
			inputAtomic: "74000000000000000000", inputQBTC: "74",
			outputAtomic: "73999999999999999998", outputQBTC: "73.999999999999999998",
			feeAtomic: "2", feeQBTC: "0.000000000000000002",
		},
		{
			proof: combinedProof, explicitHeight: true,
			inputs:      []map[string]any{receiptOutput(minimumOutput, "0.000000000000000001"), receiptOutput(expectedRecipient, "25")},
			outputs:     []map[string]any{receiptOutput(combinedOutput, "25")},
			inputAtomic: "25000000000000000001", inputQBTC: "25.000000000000000001",
			outputAtomic: "25000000000000000000", outputQBTC: "25",
			feeAtomic: "1", feeQBTC: "0.000000000000000001",
		},
	}
	for _, tc := range payments {
		proof := tc.proof
		args := []string{"receipt", "--manifest", path, "--rpc", "http://" + observer.settings.RPC,
			"--tx-hash", proof.TransactionHash}
		if tc.explicitHeight {
			args = append(args, "--height", strconv.FormatUint(proof.Height, 10))
		}
		var got map[string]any
		readNodeCommand(t, binary, &got, args...)
		want, err := json.Marshal(map[string]any{
			"chain_id": manifest.ChainID(), "execution_height": proof.Height, "block_hash": proof.BlockHash,
			"app_hash": proof.AppHash, "results_hash": proof.ResultsHash, "burned_fees": proof.BurnedFees,
			"transaction_id": proof.TransactionID, "transaction_hash": proof.TransactionHash,
			"inputs": tc.inputs, "outputs": tc.outputs,
			"input_total_atomic": tc.inputAtomic, "input_total_qbtc": tc.inputQBTC,
			"output_total_atomic": tc.outputAtomic, "output_total_qbtc": tc.outputQBTC,
			"fee_atomic": tc.feeAtomic, "fee_qbtc": tc.feeQBTC,
		})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(got)
		if err != nil || !bytes.Equal(raw, want) {
			t.Fatalf("unexpected payment receipt: got %s, want %s (error: %v)", raw, want, err)
		}
	}
	reject("was not committed", "receipt", "--manifest", path, "--rpc", "http://"+observer.settings.RPC,
		"--tx-hash", sent.TransactionHash, "--height", strconv.FormatInt(combinedHeight, 10))
	// Check the embedded data independently of the page's rendering code.
	explorerPath := filepath.Join(dir, "explorer.html")
	explorerCtx, cancelExplorer := context.WithTimeout(t.Context(), 25*time.Second)
	result, err := exec.CommandContext(explorerCtx, binary, "explorer", "--manifest", path,
		"--rpc", "http://"+observer.settings.RPC, "--height", strconv.FormatInt(combinedHeight, 10),
		"--out", explorerPath).CombinedOutput()
	cancelExplorer()
	if err != nil {
		t.Fatalf("export explorer: %v\n%s", err, result)
	}
	page, err := os.ReadFile(explorerPath)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, opened := bytes.Cut(page, []byte(`<script id="data" type="application/json">`))
	data, _, closed := bytes.Cut(rest, []byte("</script>"))
	if !opened || !closed {
		t.Fatal("explorer page is missing the embedded data script")
	}
	var explorer struct {
		ChainID    string            `json:"chain_id"`
		Height     uint64            `json:"execution_height"`
		BurnedFees string            `json:"burned_fees_qbtc"`
		Balances   map[string]string `json:"balances"`
		Genesis    []map[string]any  `json:"genesis"`
		Blocks     []struct {
			Height       uint64 `json:"height"`
			BlockHash    string `json:"block_hash"`
			AppHash      string `json:"app_hash"`
			ResultsHash  string `json:"results_hash"`
			Transactions []struct {
				ID          string           `json:"transaction_id"`
				Hash        string           `json:"transaction_hash"`
				Inputs      []map[string]any `json:"inputs"`
				Outputs     []map[string]any `json:"outputs"`
				FeeAtomic   string           `json:"fee_atomic"`
				FeeQBTC     string           `json:"fee_qbtc"`
				InputTotal  string           `json:"input_total_qbtc"`
				OutputTotal string           `json:"output_total_qbtc"`
			} `json:"transactions"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(data, &explorer); err != nil {
		t.Fatal(err)
	}
	wantBalances := map[string]string{sender.OwnerID: "98.999999999999999997", recipient.OwnerID: "0"}
	if explorer.ChainID != manifest.ChainID() || explorer.Height != combinedProof.Height ||
		explorer.BurnedFees != "1.000000000000000003" || !maps.Equal(explorer.Balances, wantBalances) ||
		uint64(len(explorer.Blocks)) != combinedProof.Height {
		t.Fatalf("incorrect explorer summary: %s", data)
	}
	checkEntries := func(label string, got, want []map[string]any) {
		t.Helper()
		actual, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		expected, err := json.Marshal(want)
		if err != nil || !bytes.Equal(actual, expected) {
			t.Fatalf("%s: got %s, want %s (error: %v)", label, actual, expected, err)
		}
	}
	checkEntries("genesis", explorer.Genesis, payments[0].inputs)
	next := 0
	for i, block := range explorer.Blocks {
		if block.Height != uint64(i+1) || block.Transactions == nil {
			t.Fatalf("expected block %d with a transaction array, got %+v", i+1, block)
		}
		if block.Height == funding.Height && (block.BlockHash != funding.BlockHash ||
			block.AppHash != funding.AppHash || block.ResultsHash != funding.ResultsHash) {
			t.Fatalf("empty block disagrees with the funding proof: %+v", block)
		}
		if next == len(payments) || block.Height != payments[next].proof.Height {
			if len(block.Transactions) != 0 {
				t.Fatalf("expected an empty block at height %d", block.Height)
			}
			continue
		}
		tc := payments[next]
		proof := tc.proof
		if block.BlockHash != proof.BlockHash || block.AppHash != proof.AppHash ||
			block.ResultsHash != proof.ResultsHash || len(block.Transactions) != 1 {
			t.Fatalf("explorer block disagrees with proof at height %d: %+v", block.Height, block)
		}
		tx := block.Transactions[0]
		if tx.ID != proof.TransactionID || tx.Hash != proof.TransactionHash ||
			tx.FeeAtomic != tc.feeAtomic || tx.FeeQBTC != tc.feeQBTC ||
			tx.InputTotal != tc.inputQBTC || tx.OutputTotal != tc.outputQBTC {
			t.Fatalf("incorrect explorer payment at height %d: %+v", block.Height, tx)
		}
		checkEntries("inputs", tx.Inputs, tc.inputs)
		checkEntries("outputs", tx.Outputs, tc.outputs)
		next++
	}
	if next != len(payments) {
		t.Fatalf("explorer contains %d of %d payments", next, len(payments))
	}
	// Query the historical balances after the recipient has spent both outputs.
	for _, tc := range []struct {
		owner  string
		amount utxo.Amount
		count  int
	}{{sender.OwnerID, senderBalance, 1}, {recipient.OwnerID, recipientBalance, 2}} {
		var got struct {
			Height  uint64                 `json:"execution_height"`
			Owner   string                 `json:"owner_id"`
			AppHash string                 `json:"app_hash"`
			Atomic  string                 `json:"balance_atomic"`
			QBTC    string                 `json:"balance_qbtc"`
			Outputs []abciapp.OutputRecord `json:"unspent_outputs"`
		}
		readNodeCommand(t, binary, &got, "balance", "--manifest", path, "--rpc", "http://"+observer.settings.RPC,
			"--height", strconv.FormatInt(minimumHeight, 10), "--owner-id", tc.owner)
		if got.Height != uint64(minimumHeight) || got.AppHash != minimumPaid.AppHash || got.Owner != tc.owner ||
			got.Atomic != tc.amount.String() || got.QBTC != tc.amount.QBTCString() || len(got.Outputs) != tc.count {
			t.Fatalf("unexpected historical balance: %+v", got)
		}
		if tc.owner == recipient.OwnerID && !slices.Equal(got.Outputs, minimumPaid.Unspent) {
			t.Fatal("balance disagrees with the verified recipient outputs")
		}
	}
	// Freeze the chain so a signed successor cannot appear during replay.
	for _, n := range nodes {
		n.stop(t)
	}
	balanceCtx, cancelBalance := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancelBalance()
	tip, err := observer.client.Status(balanceCtx)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"balance", "preview", "receipt", "explorer"} {
		for {
			last := tip.SyncInfo.LatestBlockHeight
			args := []string{command, "--manifest", path, "--rpc", "http://" + observer.settings.RPC,
				"--height", strconv.FormatInt(last, 10)}
			unverified := filepath.Join(dir, fmt.Sprintf("unverified-%d.html", last))
			switch command {
			case "explorer":
				args = append(args, "--out", unverified)
			case "receipt":
				args = append(args, "--tx-hash", combined.TransactionHash)
			case "preview":
				args = append(args, "--owner-id", sender.OwnerID, "--to", recipient.OwnerID, "--amount", "1", "--fee", "0")
			case "balance":
				args = append(args, "--owner-id", sender.OwnerID)
			}
			cmd := exec.CommandContext(balanceCtx, binary, args...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			raw, err := cmd.Output()
			if err != nil && len(raw) == 0 && strings.Contains(stderr.String(), fmt.Sprintf("read commit at height %d:", last+1)) {
				if command == "explorer" {
					if _, statErr := os.Lstat(unverified); !os.IsNotExist(statErr) {
						t.Fatalf("unverified explorer file must be absent, got %v", statErr)
					}
				}
				break
			}
			// A final in-flight block can reach the observer after validator shutdown.
			current, statusErr := observer.client.Status(balanceCtx)
			if err != nil || statusErr != nil || current.SyncInfo.LatestBlockHeight <= last {
				t.Fatalf("expected missing signed successor and no output, got %q, %v, %s (status: %v)", raw, err, stderr.String(), statusErr)
			}
			tip = current
		}
	}

	t.Logf("two-input exact spend %s finalized at height %d. Four validators and observer agreed on AppHash %s, results hash %s, and cumulative burned fees %s atomic units",
		combined.TransactionHash, combinedHeight, combinedProof.AppHash, combinedProof.ResultsHash, combinedProof.BurnedFees)
}

func readNodeCommand(t *testing.T, binary string, out any, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, binary, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("qbtc-node %s: %v\n%s", args[0], err, raw)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("decode qbtc-node %s result: %v\n%s", args[0], err, raw)
	}
}

func collectTransferEvidence(t *testing.T, binary, manifest, referenceRPC, observerRPC string,
	height int64, receipt any, transactionID, appHash, resultsHash, sender, recipient string,
	funding, outputs []abciapp.OutputRecord, fee string,
) {
	t.Helper()
	receiptPath := filepath.Join(t.TempDir(), "submission.json")
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receiptPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	collector := os.Getenv("QBTC_TEST_TRANSFER_COLLECTOR")
	if collector == "" {
		collector = "../scripts/collect-testnet-transfer.py"
	}
	args := []string{collector, "--node", binary,
		"--manifest", manifest, "--reference-rpc", referenceRPC, "--observer-rpc", observerRPC,
		"--receipt", receiptPath, "--height", strconv.FormatInt(height, 10),
		"--sender", sender, "--recipient", recipient, "--amount", outputs[0].Amount}
	inputArgs := func(inputs []abciapp.OutputRecord) []string {
		withInputs := slices.Clone(args)
		for _, input := range inputs {
			withInputs = append(withInputs, "--input", fmt.Sprintf("%s:%02d", strings.ToUpper(input.TxID), input.Index))
		}
		return withInputs
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	raw, err = exec.CommandContext(ctx, "python3", append(inputArgs(funding), "--fee", fee)...).CombinedOutput()
	if err != nil {
		t.Fatalf("collect verified transfer evidence: %v\n%s", err, raw)
	}
	var report struct {
		SpentInput  *abciapp.OutputRecord  `json:"spent_input"`
		SpentInputs []abciapp.OutputRecord `json:"spent_inputs"`
		Outputs     []abciapp.OutputRecord `json:"outputs"`
		Fee         string                 `json:"burned_fee"`
		Anchor      struct {
			Height        int64  `json:"execution_height"`
			TransactionID string `json:"transaction_id"`
			AppHash       string `json:"app_hash"`
			ResultsHash   string `json:"results_hash"`
		} `json:"transfer_anchor"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	fundingMatches := report.SpentInput == nil && slices.Equal(report.SpentInputs, funding)
	if len(funding) == 1 {
		fundingMatches = report.SpentInput != nil && *report.SpentInput == funding[0] && len(report.SpentInputs) == 0
	}
	if report.Anchor.Height != height || report.Anchor.TransactionID != transactionID ||
		report.Anchor.AppHash != appHash || report.Anchor.ResultsHash != resultsHash ||
		!fundingMatches || !slices.Equal(report.Outputs, outputs) || report.Fee != fee {
		t.Fatalf("unexpected operator evidence: %s", raw)
	}
	badCtx, badCancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer badCancel()
	wrongArgs, notice := append(inputArgs(funding), "--fee", fee+"0"), "fee delta"
	if len(funding) > 1 {
		reordered := slices.Clone(funding)
		slices.Reverse(reordered)
		wrongArgs = append(inputArgs(reordered), "--fee", fee)
		notice = "authenticated transaction inputs do not match --input order"
	}
	command := exec.CommandContext(badCtx, "python3", wrongArgs...)
	var diagnostics bytes.Buffer
	command.Stderr = &diagnostics
	raw, err = command.Output()
	if err == nil || len(raw) != 0 || !strings.Contains(diagnostics.String(), notice) {
		t.Fatalf("expected no report and %q diagnostic, got %q, %q, %v", notice, raw, diagnostics.String(), err)
	}
	t.Logf("collector verified %d input(s) through separate endpoints at height %d", len(funding), height)
}
