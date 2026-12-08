//go:build devnet_integration

package devnet

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	circl "github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/mempool"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/privval"
	"github.com/cometbft/cometbft/proxy"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const validatorHomeEnv = "QBTC_TEST_VALIDATOR_HOME"

type settings struct {
	RPC            string
	P2P            string
	Peers          string
	Crash          *crashSpec `json:",omitempty"`
	RecoveryHeight int64      `json:",omitempty"`
}

type localNode struct {
	home     string
	settings settings
	nodeID   p2p.ID
	client   *rpc.HTTP
	cmd      *exec.Cmd
	done     chan error
}

func TestValidatorProcess(t *testing.T) {
	home := os.Getenv(validatorHomeEnv)
	if home == "" {
		t.Skip("child process of the four-validator devnet")
	}
	raw, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var setup settings
	if err := json.Unmarshal(raw, &setup); err != nil {
		t.Fatal(err)
	}
	config := cfg.DefaultConfig().SetRoot(home)
	config.Moniker = filepath.Base(home)
	config.RPC.ListenAddress = "tcp://" + setup.RPC
	config.P2P.ListenAddress = "tcp://" + setup.P2P
	config.P2P.ExternalAddress = setup.P2P
	config.P2P.PersistentPeers = setup.Peers
	config.P2P.AllowDuplicateIP = true
	config.P2P.AddrBookStrict = false
	config.P2P.PexReactor = false
	config.P2P.PersistentPeersMaxDialPeriod = time.Second
	config.StateSync.Enable = false
	config.Storage.DiscardABCIResponses = false
	config.TxIndex.Indexer = "kv"
	config.Consensus.CreateEmptyBlocks = true
	config.Consensus.TimeoutPropose = 800 * time.Millisecond
	config.Consensus.TimeoutPrevote = 200 * time.Millisecond
	config.Consensus.TimeoutPrecommit = 200 * time.Millisecond
	config.Consensus.TimeoutCommit = 250 * time.Millisecond
	if err := config.ValidateBasic(); err != nil {
		t.Fatal(err)
	}

	engineGenesis, err := os.ReadFile(config.GenesisFile())
	if err != nil {
		t.Fatal(err)
	}
	app, err := abciapp.Open(filepath.Join(home, "data", "utxo.db"), engineGenesis)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	genesisProvider := func() (*types.GenesisDoc, error) {
		_, doc, err := genesis.ParseCometGenesis(engineGenesis)
		return doc, err
	}
	nodeKey, err := p2p.LoadNodeKey(config.NodeKeyFile())
	if err != nil {
		t.Fatal(err)
	}
	signer := privval.LoadFilePV(config.PrivValidatorKeyFile(), config.PrivValidatorStateFile())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := log.NewFilter(log.NewTMLogger(log.NewSyncWriter(os.Stderr)), log.AllowError())
	var application abci.Application = app
	dbProvider := cfg.DefaultDBProvider
	if setup.Crash != nil {
		hook := &crashHook{Application: app, home: home, spec: *setup.Crash}
		application, dbProvider = hook, hook.openDB
	}
	validator, err := node.NewNodeWithContext(ctx, config, signer, nodeKey, proxy.NewLocalClientCreator(application),
		genesisProvider, dbProvider, node.DefaultMetricsProvider(config.Instrumentation), logger)
	if err != nil {
		t.Fatal(err)
	}
	if setup.RecoveryHeight != 0 {
		recordRecoveredState(t, ctx, app, home, setup.RecoveryHeight)
	}
	if err := validator.Start(); err != nil {
		t.Fatal(err)
	}
	var failure error
	select {
	case <-ctx.Done():
	case <-app.Failed():
		failure = app.Failure()
	}
	if err := validator.Stop(); err != nil {
		t.Fatal(err)
	}
	validator.Wait()
	if failure != nil {
		t.Fatalf("QBTC ledger halted: %v", failure)
	}
}

func TestFourValidators(t *testing.T) {
	manifest, validators := makeNetwork(t)
	verifier := NewVerifier(manifest)
	started := time.Now()
	for _, n := range validators {
		n.start(t)
	}
	for _, n := range validators {
		waitHeight(t, n, 5)
	}
	t.Logf("four validators reached height 5 after %s", time.Since(started).Round(time.Millisecond))

	ledgerGenesis := manifest.LedgerGenesis()
	alice, aliceSecret := circl.NewKeyFromSeed(&[circl.SeedSize]byte{1})
	bob, _ := circl.NewKeyFromSeed(&[circl.SeedSize]byte{2})
	aliceOwner := utxo.OwnerID([circl.PublicKeySize]byte(alice.Bytes()))
	bobOwner := utxo.OwnerID([circl.PublicKeySize]byte(bob.Bytes()))
	coin := uint64(utxo.AtomicUnitsPerQBTC)
	previous := ledgerGenesis.Allocations[0]
	input := utxo.Outpoint{TxID: utxo.GenesisTxID(ledgerGenesis.NetworkID)}
	if previous.OwnerID != aliceOwner {
		t.Fatal("devnet allocation does not match Alice's disposable signing key")
	}

	transfer := func(n *localNode, recipient, burn uint64) (abciapp.StateSnapshot, utxo.Snapshot) {
		t.Helper()
		change := utxo.Output{Amount: previous.Amount - recipient - burn, ConditionType: utxo.ConditionMLDSA65, OwnerID: aliceOwner}
		payment := utxo.Output{Amount: recipient, ConditionType: utxo.ConditionMLDSA65, OwnerID: bobOwner}
		tx := utxo.Transaction{
			Body: utxo.Body{NetworkID: ledgerGenesis.NetworkID, Inputs: []utxo.Outpoint{input},
				Outputs: []utxo.Output{payment, change}},
			Witnesses: make([]utxo.Witness, 1),
		}
		message, err := utxo.SpendMessage(tx.Body, 0, previous)
		if err != nil {
			t.Fatal(err)
		}
		copy(tx.Witnesses[0].PublicKey[:], alice.Bytes())
		if err := circl.SignTo(aliceSecret, message, []byte(utxo.SpendContext), false, tx.Witnesses[0].Signature[:]); err != nil {
			t.Fatal(err)
		}
		raw, err := utxo.EncodeTransaction(tx)
		if err != nil {
			t.Fatal(err)
		}
		height, txID, expected := confirmTransfer(t, n, manifest, verifier, raw)
		gotPayment, ok := expected.UTXOs[utxo.Outpoint{TxID: txID}]
		gotChange := expected.UTXOs[utxo.Outpoint{TxID: txID, Index: 1}]
		_, oldExists := expected.UTXOs[input]
		if !ok || oldExists || gotPayment != payment || gotChange != change {
			t.Fatal("authenticated replay did not produce the expected transfer outputs")
		}
		input, previous = utxo.Outpoint{TxID: txID, Index: 1}, change
		snapshot := waitState(t, n, height)
		checkState(t, snapshot, expected)
		return snapshot, expected
	}

	baselineState, baseline := transfer(validators[0], 10*coin, coin)
	requireFees(t, baselineState, coin)
	validators[3].stop(t)
	degradedState, degraded := transfer(validators[0], 7*coin, coin)
	if degraded.Height <= baseline.Height {
		t.Fatal("offline transfer did not finalize at a new height")
	}
	requireFees(t, degradedState, 2*coin)
	for _, n := range validators[:3] {
		compareOutputs(t, waitState(t, n, int64(degraded.Height)), degradedState)
		verifyAnchor(t, n, verifier, degraded)
	}

	validators[2].stop(t)
	assertQuorumStalls(t, validators[:2], verifier)
	validators[2].start(t)
	restoredState, restored := transfer(validators[0], 3*coin, 0)
	requireFees(t, restoredState, 2*coin)
	if restored.Height <= degraded.Height {
		t.Fatal("restored quorum did not finalize a new transfer")
	}
	validators[3].start(t)
	for _, n := range validators {
		compareOutputs(t, waitState(t, n, int64(restored.Height)), restoredState)
		verifyAnchor(t, n, verifier, restored)
	}

	for _, n := range validators {
		n.stop(t)
	}
	for _, n := range validators {
		n.start(t)
	}
	restartedState, restarted := transfer(validators[0], 2*coin, coin)
	if restarted.Height <= restored.Height {
		t.Fatal("whole-network restart did not finalize a new transfer")
	}
	requireFees(t, restartedState, 3*coin)
	for _, n := range validators {
		compareOutputs(t, waitState(t, n, int64(restarted.Height)), restartedState)
		verifyAnchor(t, n, verifier, restarted)
	}
	t.Logf("verified transfer heights: baseline=%d offline=%d restored=%d restarted=%d", baseline.Height, degraded.Height, restored.Height, restarted.Height)
}

func makeNetwork(t *testing.T) (*genesis.Manifest, []*localNode) {
	t.Helper()
	raw, err := os.ReadFile("../genesis/testdata/devnet-v0.1.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := genesis.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	var reservations []net.Listener
	defer func() {
		for _, listener := range reservations {
			listener.Close()
		}
	}()
	reserve := func() string {
		t.Helper()
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		reservations = append(reservations, listener)
		return listener.Addr().String()
	}
	validators := make([]*localNode, 4)
	for i := range validators {
		home := filepath.Join(root, fmt.Sprintf("validator-%d", i+1))
		cfg.EnsureRoot(home)
		config := cfg.DefaultConfig().SetRoot(home)
		if err := manifest.CometGenesis().SaveAs(config.GenesisFile()); err != nil {
			t.Fatal(err)
		}
		privateKey, err := cometml.GenPrivKeyFromSeed((&[32]byte{byte(0xa1 + i)})[:])
		if err != nil {
			t.Fatal(err)
		}
		privval.NewFilePV(privateKey, config.PrivValidatorKeyFile(), config.PrivValidatorStateFile()).Save()
		nodeKey, err := p2p.LoadOrGenNodeKey(config.NodeKeyFile())
		if err != nil {
			t.Fatal(err)
		}
		setup := settings{RPC: reserve(), P2P: reserve()}
		client, err := rpc.New("http://"+setup.RPC, "/websocket")
		if err != nil {
			t.Fatal(err)
		}
		n := &localNode{home: home, settings: setup, nodeID: nodeKey.ID(), client: client}
		validators[i] = n
		t.Cleanup(func() { n.stop(t) })
	}
	for _, n := range validators {
		var peers []string
		for _, peer := range validators {
			if n != peer {
				peers = append(peers, string(peer.nodeID)+"@"+peer.settings.P2P)
			}
		}
		n.settings.Peers = strings.Join(peers, ",")
		n.writeSettings(t)
	}
	return manifest, validators
}

func (n *localNode) writeSettings(t *testing.T) {
	t.Helper()
	data, err := json.Marshal(n.settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.home, "settings.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func (n *localNode) start(t *testing.T) {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(n.home, "validator.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cmd := exec.Command(os.Args[0], "-test.run", "^TestValidatorProcess$")
	cmd.Env = append(os.Environ(), validatorHomeEnv+"="+n.home)
	cmd.Stdout, cmd.Stderr = file, file
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	n.cmd, n.done = cmd, make(chan error, 1)
	go func(done chan<- error) { done <- cmd.Wait() }(n.done)
}

func (n *localNode) stop(t *testing.T) {
	t.Helper()
	if n.cmd == nil {
		return
	}
	if err := n.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("stop %s: %v", filepath.Base(n.home), err)
	}
	select {
	case err := <-n.done:
		if err != nil {
			t.Errorf("validator %s: %v\n%s", filepath.Base(n.home), err, n.tail())
		}
	case <-time.After(10 * time.Second):
		_ = n.cmd.Process.Kill()
		<-n.done
		t.Errorf("validator %s did not stop cleanly\n%s", filepath.Base(n.home), n.tail())
	}
	n.cmd = nil
}

func (n *localNode) tail() string {
	data, err := os.ReadFile(filepath.Join(n.home, "validator.log"))
	if err != nil {
		return err.Error()
	}
	return string(data[max(0, len(data)-6000):])
}

func wait(t *testing.T, n *localNode, description string, timeout time.Duration, try func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	var last error
	for ctx.Err() == nil {
		call, end := context.WithTimeout(ctx, 1500*time.Millisecond)
		last = try(call)
		end()
		if last == nil {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(120 * time.Millisecond):
		}
	}
	t.Fatalf("%s: %v\n%s", description, last, n.tail())
}

func waitHeight(t *testing.T, n *localNode, height int64) {
	t.Helper()
	wait(t, n, "validator height", 45*time.Second, func(ctx context.Context) error {
		status, err := n.client.Status(ctx)
		if err != nil {
			return err
		}
		if status.SyncInfo.LatestBlockHeight < height || status.SyncInfo.CatchingUp {
			return fmt.Errorf("height %d, catching_up=%t", status.SyncInfo.LatestBlockHeight, status.SyncInfo.CatchingUp)
		}
		return nil
	})
}

func waitState(t *testing.T, n *localNode, height int64) abciapp.StateSnapshot {
	t.Helper()
	var snapshot abciapp.StateSnapshot
	wait(t, n, "durable state", 30*time.Second, func(ctx context.Context) error {
		result, err := n.client.ABCIQuery(ctx, abciapp.StatePath, nil)
		if err != nil {
			return err
		}
		if result.Response.Code != 0 || result.Response.Height < height {
			return fmt.Errorf("query returned code %d, height %d", result.Response.Code, result.Response.Height)
		}
		return json.Unmarshal(result.Response.Value, &snapshot)
	})
	return snapshot
}

func confirmTransfer(t *testing.T, n *localNode, manifest *genesis.Manifest, verifier *Verifier, raw []byte) (int64, utxo.Hash, utxo.Snapshot) {
	t.Helper()
	txID, transportID, err := utxo.TransactionIDs(raw)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, n, "admit signed transfer", 15*time.Second, func(ctx context.Context) error {
		result, err := n.client.BroadcastTxSync(ctx, raw)
		if err != nil {
			if strings.Contains(err.Error(), mempool.ErrTxInCache.Error()) {
				return nil // Reconcile by polling and authenticating the exact transaction below.
			}
			return err
		}
		if result.Code != 0 || !bytes.Equal(result.Hash, transportID[:]) {
			return fmt.Errorf("unexpected admission code %d: %s", result.Code, result.Log)
		}
		return nil
	})
	var inclusion *ctypes.ResultTx
	wait(t, n, "include signed transfer", 30*time.Second, func(ctx context.Context) error {
		var err error
		inclusion, err = n.client.Tx(ctx, transportID[:], true)
		return err
	})
	if !bytes.Equal(inclusion.Tx, raw) || !bytes.Equal(inclusion.Hash, transportID[:]) ||
		inclusion.Proof.Proof.Index != int64(inclusion.Index) {
		t.Fatal("RPC receipt does not match the broadcast bytes and proof index")
	}
	height := inclusion.Height
	waitHeight(t, n, height+1)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	commit, err := n.client.Commit(ctx, &height)
	if err != nil {
		t.Fatal(err)
	}
	gotTxID, gotTransportID, err := verifier.VerifyTransaction(height, &commit.SignedHeader, raw, inclusion.Proof)
	if err != nil || gotTxID != txID || gotTransportID != transportID {
		t.Fatalf("transaction proof: ids %x/%x, error %v", gotTxID, gotTransportID, err)
	}
	modified := bytes.Clone(raw)
	modified[len(modified)-1] ^= 1
	if _, _, err := verifier.VerifyTransaction(height, &commit.SignedHeader, modified, inclusion.Proof); err == nil {
		t.Fatal("proof accepted a modified broadcast transaction")
	}
	oversize := inclusion.Proof
	oversize.Proof.Total = utxo.MaxBlockInputs + 1
	if _, _, err := verifier.VerifyTransaction(height, &commit.SignedHeader, raw, oversize); err == nil {
		t.Fatal("proof accepted an out-of-range transaction count")
	}
	if _, err := ResultCommitment(1, []*abci.ExecTxResult{&inclusion.TxResult}); err != nil {
		t.Fatal(err)
	}
	snapshot := replayThrough(t, ctx, n, manifest, verifier, height)
	return height, txID, snapshot
}

func replayThrough(t *testing.T, ctx context.Context, n *localNode, manifest *genesis.Manifest, verifier *Verifier, last int64) utxo.Snapshot {
	t.Helper()
	configuration := manifest.LedgerGenesis()
	ledger, err := utxo.Open(filepath.Join(t.TempDir(), "replay.db"), configuration)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	appHash, err := ledger.InitChain(configuration)
	if err != nil {
		t.Fatal(err)
	}
	var previousID types.BlockID
	// CometBFT's height-zero handshake starts from its empty Merkle root.
	resultsHash, err := ResultCommitment(0, nil)
	if err != nil {
		t.Fatal(err)
	}
	for height := int64(1); height <= last+1; height++ {
		signed, err := n.client.Commit(ctx, &height)
		if err != nil {
			t.Fatal(err)
		}
		got, err := n.client.Block(ctx, &height)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifier.VerifyBlock(height, &signed.SignedHeader, got.Block); err != nil {
			t.Fatalf("verify height %d: %v", height, err)
		}
		if !got.BlockID.Equals(signed.Commit.BlockID) || !signed.Header.LastBlockID.Equals(previousID) ||
			!bytes.Equal(signed.Header.AppHash, appHash[:]) || !bytes.Equal(signed.Header.LastResultsHash, resultsHash) {
			t.Fatalf("height %d anchor mismatch: block ID=%t, parent=%t, app=%x want %x, results=%x want %x", height,
				got.BlockID.Equals(signed.Commit.BlockID), signed.Header.LastBlockID.Equals(previousID),
				signed.Header.AppHash, appHash, signed.Header.LastResultsHash, resultsHash)
		}
		if height == last+1 {
			break
		}
		previousID = signed.Commit.BlockID
		txs := got.Block.Txs.ToSliceOfBytes()
		result, err := ledger.CommitBlock(utxo.Block{
			Height: uint64(height), Hash: utxo.Hash(previousID.Hash), Transactions: txs,
		})
		if err != nil {
			t.Fatalf("replay height %d: %v", height, err)
		}
		results, err := n.client.BlockResults(ctx, &height)
		if err != nil {
			t.Fatal(err)
		}
		if results.Height != height || len(results.FinalizeBlockEvents) != 0 || len(results.ValidatorUpdates) != 0 ||
			results.ConsensusParamUpdates != nil || !bytes.Equal(results.AppHash, result.AppHash[:]) {
			t.Fatalf("unexpected finalize metadata at height %d", height)
		}
		resultsHash, err = ResultCommitment(len(txs), results.TxsResults)
		if err != nil {
			t.Fatal(err)
		}
		appHash = result.AppHash
	}
	snapshot, err := ledger.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func assertQuorumStalls(t *testing.T, validators []*localNode, verifier *Verifier) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	time.Sleep(time.Second) // Drain decisions already signed before shutdown.
	var heights []int64
	for _, n := range validators {
		status, err := n.client.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		heights = append(heights, status.SyncInfo.LatestBlockHeight)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for i, n := range validators {
			status, err := n.client.Status(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if status.SyncInfo.LatestBlockHeight > heights[i] {
				height := status.SyncInfo.LatestBlockHeight
				commit, err := n.client.Commit(ctx, &height)
				if err == nil {
					err = verifier.VerifyCommit(height, &commit.SignedHeader)
				}
				t.Fatalf("height advanced without quorum to %d (commit verification: %v)", height, err)
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// Verify every validator's signed commitment at the same execution height,
// even if its latest diagnostic snapshot has advanced through empty blocks.
func verifyAnchor(t *testing.T, n *localNode, verifier *Verifier, expected utxo.Snapshot) {
	t.Helper()
	height := int64(expected.Height)
	successor := height + 1
	waitHeight(t, n, successor)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	current, err := n.client.Commit(ctx, &height)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifier.VerifyCommit(height, &current.SignedHeader); err != nil {
		t.Fatal(err)
	}
	next, err := n.client.Commit(ctx, &successor)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifier.VerifyCommit(successor, &next.SignedHeader); err != nil {
		t.Fatal(err)
	}
	results, err := n.client.BlockResults(ctx, &height)
	if err != nil {
		t.Fatal(err)
	}
	resultsHash, err := ResultCommitment(int(expected.TransactionCount), results.TxsResults)
	if err != nil {
		t.Fatal(err)
	}
	if results.Height != height || !bytes.Equal(current.Commit.BlockID.Hash, expected.LastBlockHash[:]) ||
		!next.Header.LastBlockID.Equals(current.Commit.BlockID) ||
		!bytes.Equal(results.AppHash, expected.AppHash[:]) ||
		!bytes.Equal(next.Header.AppHash, expected.AppHash[:]) ||
		!bytes.Equal(next.Header.LastResultsHash, resultsHash) {
		t.Fatalf("validator %s does not agree with authenticated replay at height %d", filepath.Base(n.home), height)
	}
}

func checkState(t *testing.T, got abciapp.StateSnapshot, expected utxo.Snapshot) {
	t.Helper()
	if got.ExecutionHeight < expected.Height || got.NetworkID != hex.EncodeToString(expected.NetworkID[:]) ||
		got.GenesisSupply != strconv.FormatUint(expected.GenesisSupply, 10) ||
		got.BurnedFees != strconv.FormatUint(expected.BurnedFees, 10) || len(got.UTXOs) != len(expected.UTXOs) {
		t.Fatalf("reported durable state disagrees with authenticated replay at height %d", expected.Height)
	}
	if got.ExecutionHeight == expected.Height && got.AppHash != hex.EncodeToString(expected.AppHash[:]) {
		t.Fatalf("reported durable hash differs from authenticated state at height %d", expected.Height)
	}
	seen := make(map[utxo.Outpoint]struct{}, len(got.UTXOs))
	for _, record := range got.UTXOs {
		raw, err := hex.DecodeString(record.TxID)
		if err != nil || len(raw) != len(utxo.Hash{}) {
			t.Fatalf("invalid reported transaction ID %q", record.TxID)
		}
		outpoint := utxo.Outpoint{TxID: utxo.Hash(raw), Index: record.Index}
		if _, duplicate := seen[outpoint]; duplicate {
			t.Fatalf("duplicate reported outpoint %+v", outpoint)
		}
		seen[outpoint] = struct{}{}
		output, exists := expected.UTXOs[outpoint]
		if !exists || record.Amount != strconv.FormatUint(output.Amount, 10) ||
			record.OwnerID != hex.EncodeToString(output.OwnerID[:]) || record.ConditionType != output.ConditionType {
			t.Fatalf("reported output does not match authenticated replay: %+v", record)
		}
	}
}

func compareOutputs(t *testing.T, got, expected abciapp.StateSnapshot) {
	t.Helper()
	if got.NetworkID != expected.NetworkID || got.BurnedFees != expected.BurnedFees ||
		got.GenesisSupply != expected.GenesisSupply || !slices.Equal(got.UTXOs, expected.UTXOs) {
		t.Fatalf("validator output set disagrees after recovery: %+v", got)
	}
}

func requireFees(t *testing.T, state abciapp.StateSnapshot, amount uint64) {
	t.Helper()
	if state.BurnedFees != strconv.FormatUint(amount, 10) {
		t.Fatalf("burned fees: %s, want %d", state.BurnedFees, amount)
	}
}
