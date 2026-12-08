//go:build devnet_integration

package devnet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	circl "github.com/cloudflare/circl/sign/mldsa/mldsa65"
	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	cmtstate "github.com/cometbft/cometbft/proto/tendermint/state"
	cmstate "github.com/cometbft/cometbft/state"
	cmstore "github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
	"github.com/qubitcdev-code/QBTC/genesis"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
)

type crashPoint string

const (
	afterDecision     crashPoint = "after-decision-before-execution"
	afterInitDurable  crashPoint = "after-durable-init-chain"
	afterFinalize     crashPoint = "after-finalize-block"
	afterLedgerCommit crashPoint = "after-durable-ledger-commit"
	beforeEngineSave  crashPoint = "before-comet-state-write"
	crashMarker                  = "commit-crash.json"
	recoveryMarker               = "commit-recovery.json"
)

type crashSpec struct {
	Point       crashPoint
	Transaction []byte
}

type crashEvent struct {
	PID         int
	Point       crashPoint
	Height      int64
	BlockHash   []byte
	AppHash     []byte
	ResultsHash []byte
}

type crashHook struct {
	abci.Application
	home string
	spec crashSpec

	// The in-process ABCI client serializes FinalizeBlock and Commit.
	pending   *crashEvent
	committed atomic.Pointer[crashEvent]
}

func (h *crashHook) InitChain(ctx context.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	res, err := h.Application.InitChain(ctx, req)
	if err == nil && h.spec.Point == afterInitDurable {
		h.halt(&crashEvent{PID: os.Getpid(), Point: h.spec.Point, AppHash: bytes.Clone(res.AppHash)})
	}
	return res, err
}

func (h *crashHook) FinalizeBlock(ctx context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	if !slices.ContainsFunc(req.Txs, func(raw []byte) bool { return bytes.Equal(raw, h.spec.Transaction) }) {
		return h.Application.FinalizeBlock(ctx, req)
	}
	event := &crashEvent{
		PID: os.Getpid(), Point: h.spec.Point, Height: req.Height, BlockHash: bytes.Clone(req.Hash),
	}
	if h.spec.Point == afterDecision {
		// CometBFT reaches this call after persisting the decided block, before the application executes it.
		h.halt(event)
	}
	res, err := h.Application.FinalizeBlock(ctx, req)
	if err != nil {
		return res, err
	}
	resultsHash, err := ResultCommitment(len(req.Txs), res.TxResults)
	if err != nil {
		return nil, err
	}
	event.AppHash, event.ResultsHash = bytes.Clone(res.AppHash), resultsHash
	h.pending = event
	if h.spec.Point == afterFinalize {
		h.halt(event)
	}
	return res, nil
}

func (h *crashHook) Commit(ctx context.Context, req *abci.RequestCommit) (*abci.ResponseCommit, error) {
	res, err := h.Application.Commit(ctx, req)
	if err != nil || h.pending == nil {
		return res, err
	}
	event := h.pending
	h.pending = nil
	if h.spec.Point == afterLedgerCommit {
		h.halt(event)
	}
	h.committed.Store(event)
	return res, nil
}

func (h *crashHook) halt(event *crashEvent) {
	data, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	marker := filepath.Join(h.home, crashMarker)
	if err := os.WriteFile(marker+".tmp", data, 0600); err != nil {
		panic(err)
	}
	if err := os.Rename(marker+".tmp", marker); err != nil {
		panic(err)
	}
	// The parent reads the marker, then kills this validator process.
	select {}
}

func (h *crashHook) openDB(ctx *cfg.DBContext) (dbm.DB, error) {
	db, err := cometnode.OpenDB(ctx)
	if err != nil || ctx.ID != "state" || h.spec.Point != beforeEngineSave {
		return db, err
	}
	return &crashStateDB{DB: db, hook: h}, nil
}

type crashStateDB struct {
	dbm.DB
	hook *crashHook
}

func (d *crashStateDB) NewBatch() dbm.Batch {
	return &crashStateBatch{Batch: d.DB.NewBatch(), hook: d.hook}
}

type crashStateBatch struct {
	dbm.Batch
	hook  *crashHook
	event *crashEvent
}

func (b *crashStateBatch) Set(key, value []byte) error {
	// CometBFT v0.40.1 writes the consensus state under stateKey in Store.Save.
	if event := b.hook.committed.Load(); event != nil && bytes.Equal(key, []byte("stateKey")) {
		var state cmtstate.State
		if err := state.Unmarshal(value); err != nil {
			return err
		}
		if state.LastBlockHeight == event.Height && bytes.Equal(state.AppHash, event.AppHash) &&
			bytes.Equal(state.LastResultsHash, event.ResultsHash) {
			b.event = event
		}
	}
	return b.Batch.Set(key, value)
}

func (b *crashStateBatch) WriteSync() error {
	if b.event != nil {
		b.hook.halt(b.event)
	}
	return b.Batch.WriteSync()
}

func recordRecoveredState(t *testing.T, ctx context.Context, app *abciapp.Application, home string, height int64) {
	t.Helper()
	// NewNodeWithContext has finished its handshake, and Start has yet to
	// begin block sync. The durable ledger must be at the exact recovery height.
	info, err := app.Info(ctx, &abci.RequestInfo{})
	if err != nil || info.AppVersion != utxo.AppVersion || info.LastBlockHeight != height {
		t.Fatalf("unexpected handshaken application info at height %d: %+v, error %v", height, info, err)
	}
	result, err := app.Query(ctx, &abci.RequestQuery{Path: abciapp.StatePath, Height: height})
	if err != nil || result.Code != 0 || result.Height != height {
		t.Fatalf("read durable state at handshaken height %d: %+v, error %v", height, result, err)
	}
	if err := os.WriteFile(filepath.Join(home, recoveryMarker), result.Value, 0600); err != nil {
		t.Fatal(err)
	}
}

func (n *localNode) killAtCommitBoundary(t *testing.T) crashEvent {
	t.Helper()
	var event crashEvent
	wait(t, n, "reach commit crash point", 30*time.Second, func(context.Context) error {
		select {
		case err := <-n.done:
			n.cmd = nil
			t.Fatalf("validator exited before SIGKILL: %v\n%s", err, n.tail())
		default:
		}
		data, err := os.ReadFile(filepath.Join(n.home, crashMarker))
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &event)
	})
	expectedPoint := n.settings.Crash.Point
	validHeight := event.Height > 1
	if expectedPoint == afterInitDurable {
		validHeight = event.Height == 0
	}
	if event.PID != n.cmd.Process.Pid || event.Point != expectedPoint || !validHeight {
		t.Fatalf("unexpected crash marker: %+v", event)
	}
	if err := n.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-n.done:
		n.cmd = nil
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("validator did not exit from SIGKILL: %v\n%s", err, n.tail())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("validator did not exit after SIGKILL")
	}
	return event
}

func TestCommitCrashRecovery(t *testing.T) {
	for _, point := range []crashPoint{afterDecision, afterFinalize, afterLedgerCommit, beforeEngineSave} {
		t.Run(string(point), func(t *testing.T) {
			manifest, validators := makeNetwork(t)
			verifier := NewVerifier(manifest)
			healthy, victim := validators[0], validators[3]
			coin := uint64(utxo.AtomicUnitsPerQBTC)
			raw, input, payment, change := signedDevnetTransfer(t, manifest, 10*coin)
			conflict, _, _, _ := signedDevnetTransfer(t, manifest, 11*coin)
			txID, transportID, err := utxo.TransactionIDs(raw)
			if err != nil {
				t.Fatal(err)
			}

			victim.settings.Crash = &crashSpec{Point: point, Transaction: raw}
			victim.writeSettings(t)
			for _, validator := range validators {
				validator.start(t)
			}
			for _, validator := range validators {
				waitHeight(t, validator, 3)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			validConflict, err := healthy.client.CheckTx(ctx, conflict)
			cancel()
			if err != nil || validConflict.Code != 0 {
				t.Fatalf("conflicting transfer is invalid before the first spend: %+v, error %v", validConflict, err)
			}
			ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
			admission, err := healthy.client.BroadcastTxSync(ctx, raw)
			cancel()
			if err != nil || admission.Code != 0 || !bytes.Equal(admission.Hash, transportID[:]) {
				t.Fatalf("admit crash-test transfer: %+v, error %v", admission, err)
			}
			event := victim.killAtCommitBoundary(t)
			checkpoint := readCrashCheckpoint(t, victim, manifest, event.Height)
			t.Logf("SIGKILL at height %d: block store %d, ledger %d, CometBFT state %d, saved result %t",
				event.Height, checkpoint.blockHeight, checkpoint.ledger.Height, checkpoint.consensus.LastBlockHeight, checkpoint.response != nil)

			waitHeight(t, healthy, event.Height+1)
			ctx, cancel = context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			expected := replayThrough(t, ctx, healthy, manifest, event.Height)
			checkTransfer := func(snapshot utxo.Snapshot) {
				t.Helper()
				_, unspent := snapshot.UTXOs[input]
				if unspent || len(snapshot.UTXOs) != 2 || snapshot.BurnedFees != coin ||
					snapshot.UTXOs[utxo.Outpoint{TxID: txID}] != payment ||
					snapshot.UTXOs[utxo.Outpoint{TxID: txID, Index: 1}] != change {
					t.Fatalf("transfer effects differ from one spend and one fee burn: %+v", snapshot)
				}
			}
			checkTransfer(expected)
			block, originalResults := committedTransfer(t, healthy, raw, expected)
			originalHash, err := ResultCommitment(1, originalResults)
			if err != nil {
				t.Fatal(err)
			}
			checkCrashCheckpoint(t, checkpoint, event, block, expected, originalResults, originalHash)

			victim.settings.Crash = nil
			victim.settings.RecoveryHeight = event.Height
			victim.writeSettings(t)
			victim.start(t)
			verifyAnchor(t, victim, verifier, expected)
			data, err := os.ReadFile(filepath.Join(victim.home, recoveryMarker))
			if err != nil {
				t.Fatal(err)
			}
			var recovered abciapp.StateSnapshot
			if err := json.Unmarshal(data, &recovered); err != nil {
				t.Fatal(err)
			}
			if recovered.ExecutionHeight != expected.Height {
				t.Fatalf("handshake recovered height %d, want %d", recovered.ExecutionHeight, expected.Height)
			}
			checkState(t, recovered, expected)
			_, recoveredResults := committedTransfer(t, victim, raw, expected)
			if !proto.Equal(recoveredResults[0], originalResults[0]) {
				t.Fatal("recovered transaction result differs from the original")
			}
			// CheckTx calls the application even if the transaction is in a node's cache.
			requireRejectedSpend(t, victim, raw, utxo.ErrOutpoint)
			requireRejectedSpend(t, victim, conflict, utxo.ErrInput)
			latest := waitState(t, victim, event.Height+1)
			checkState(t, latest, expected)
			later := int64(latest.ExecutionHeight) + 1
			waitHeight(t, victim, later+1)
			ctx, cancel = context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			postReplay := replayThrough(t, ctx, victim, manifest, later)
			checkTransfer(postReplay)
			checkState(t, waitState(t, victim, later), postReplay)
			t.Logf("verified height %d, block %x, transaction %x, transport ID %x: AppHash %x, LastResultsHash %x, %d atomic units burned once",
				event.Height, expected.LastBlockHash, txID, transportID, expected.AppHash, originalHash, expected.BurnedFees)
		})
	}
}

func requireRejectedSpend(t *testing.T, victim *localNode, raw []byte, reason error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := victim.client.CheckTx(ctx, raw)
	if err != nil || result.Code == 0 || !strings.Contains(result.Log, reason.Error()) {
		t.Fatalf("recovered validator did not reject spend with %q: %+v, error %v", reason, result, err)
	}
}

func signedDevnetTransfer(t *testing.T, manifest *genesis.Manifest, amount uint64) ([]byte, utxo.Outpoint, utxo.Output, utxo.Output) {
	t.Helper()
	g := manifest.LedgerGenesis()
	alice, secret := circl.NewKeyFromSeed(&[circl.SeedSize]byte{1})
	bob, _ := circl.NewKeyFromSeed(&[circl.SeedSize]byte{2})
	previous := g.Allocations[0]
	input := utxo.Outpoint{TxID: utxo.GenesisTxID(g.NetworkID)}
	payment := utxo.Output{
		Amount: amount, ConditionType: utxo.ConditionMLDSA65,
		OwnerID: utxo.OwnerID([circl.PublicKeySize]byte(bob.Bytes())),
	}
	change := previous
	change.Amount -= payment.Amount + utxo.AtomicUnitsPerQBTC
	tx := utxo.Transaction{
		Body:      utxo.Body{NetworkID: g.NetworkID, Inputs: []utxo.Outpoint{input}, Outputs: []utxo.Output{payment, change}},
		Witnesses: make([]utxo.Witness, 1),
	}
	message, err := utxo.SpendMessage(tx.Body, 0, previous)
	if err != nil {
		t.Fatal(err)
	}
	copy(tx.Witnesses[0].PublicKey[:], alice.Bytes())
	if err := circl.SignTo(secret, message, []byte(utxo.SpendContext), false, tx.Witnesses[0].Signature[:]); err != nil {
		t.Fatal(err)
	}
	raw, err := utxo.EncodeTransaction(tx)
	if err != nil {
		t.Fatal(err)
	}
	return raw, input, payment, change
}

type crashCheckpoint struct {
	blockHeight int64
	blockHash   []byte
	ledger      utxo.Snapshot
	consensus   cmstate.State
	response    *abci.ResponseFinalizeBlock
}

func readCrashCheckpoint(t *testing.T, victim *localNode, manifest *genesis.Manifest, height int64) crashCheckpoint {
	t.Helper()
	// Opening either database can recover its journal. Keep the original data
	// untouched until the validator starts and performs its own recovery.
	home := t.TempDir()
	if err := os.CopyFS(filepath.Join(home, "data"), os.DirFS(filepath.Join(victim.home, "data"))); err != nil {
		t.Fatal(err)
	}
	ledger, err := utxo.Open(filepath.Join(home, "data", "utxo.db"), manifest.LedgerGenesis())
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	snapshot, err := ledger.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	config := cfg.DefaultConfig().SetRoot(home)
	stateDB, err := cfg.DefaultDBProvider(&cfg.DBContext{ID: "state", Config: config})
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	store := cmstate.NewStore(stateDB, cmstate.StoreOptions{})
	consensus, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	blockDB, err := cfg.DefaultDBProvider(&cfg.DBContext{ID: "blockstore", Config: config})
	if err != nil {
		t.Fatal(err)
	}
	defer blockDB.Close()
	blocks := cmstore.NewBlockStore(blockDB)
	// The exact last response is used by the handshake when the ledger is ahead.
	response, err := store.LoadLastFinalizeBlockResponse(height)
	if err != nil {
		if victim.settings.Crash.Point != afterFinalize && victim.settings.Crash.Point != afterDecision {
			t.Fatal(err)
		}
		if _, err := store.LoadLastFinalizeBlockResponse(height - 1); err != nil {
			t.Fatalf("missing previous finalize response: %v", err)
		}
	}
	block := blocks.LoadBlockMeta(height)
	if block == nil {
		t.Fatalf("crashed validator did not persist block %d", height)
	}
	return crashCheckpoint{blocks.Height(), block.BlockID.Hash, snapshot, consensus, response}
}

func checkCrashCheckpoint(t *testing.T, checkpoint crashCheckpoint, event crashEvent, block *types.Block,
	expected utxo.Snapshot, results []*abci.ExecTxResult, resultsHash []byte) {
	t.Helper()
	if !bytes.Equal(event.BlockHash, expected.LastBlockHash[:]) {
		t.Fatalf("crash marker differs from the authenticated block at height %d", event.Height)
	}
	if event.Point == afterDecision {
		if len(event.AppHash) != 0 || len(event.ResultsHash) != 0 {
			t.Fatal("before-execution marker contains application results")
		}
	} else if !bytes.Equal(event.AppHash, expected.AppHash[:]) || !bytes.Equal(event.ResultsHash, resultsHash) {
		t.Fatalf("crash marker differs from authenticated execution at height %d", event.Height)
	}
	if checkpoint.blockHeight != event.Height || !bytes.Equal(checkpoint.blockHash, event.BlockHash) ||
		checkpoint.consensus.LastBlockHeight != event.Height-1 ||
		!checkpoint.consensus.LastBlockID.Equals(block.LastBlockID) ||
		!bytes.Equal(checkpoint.consensus.AppHash, block.AppHash) ||
		!bytes.Equal(checkpoint.consensus.LastResultsHash, block.LastResultsHash) {
		t.Fatalf("unexpected CometBFT checkpoint at the %s cut", event.Point)
	}
	if event.Point == afterFinalize || event.Point == afterDecision {
		if checkpoint.ledger.Height != uint64(event.Height-1) || !bytes.Equal(checkpoint.ledger.AppHash[:], block.AppHash) ||
			checkpoint.ledger.BurnedFees != 0 || checkpoint.response != nil {
			t.Fatal("ledger or finalize response advanced before application commit")
		}
		return
	}
	if checkpoint.ledger.State != expected.State || checkpoint.response == nil ||
		!bytes.Equal(checkpoint.response.AppHash, expected.AppHash[:]) ||
		len(checkpoint.response.TxResults) != 1 || !proto.Equal(checkpoint.response.TxResults[0], results[0]) {
		t.Fatal("ledger or finalize response differs from the committed transfer")
	}
}

func committedTransfer(t *testing.T, n *localNode, raw []byte, expected utxo.Snapshot) (*types.Block, []*abci.ExecTxResult) {
	t.Helper()
	height := int64(expected.Height)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	block, err := n.client.Block(ctx, &height)
	if err != nil {
		t.Fatal(err)
	}
	results, err := n.client.BlockResults(ctx, &height)
	if err != nil {
		t.Fatal(err)
	}
	if block.Block == nil || block.Block.Height != height || !bytes.Equal(block.Block.Hash(), expected.LastBlockHash[:]) ||
		len(block.Block.Txs) != 1 || !bytes.Equal(block.Block.Txs[0], raw) ||
		results.Height != height || len(results.TxsResults) != 1 || !bytes.Equal(results.AppHash, expected.AppHash[:]) {
		t.Fatalf("validator %s did not return the expected transfer and result at height %d", filepath.Base(n.home), height)
	}
	return block.Block, results.TxsResults
}

func TestGenesisCrashRecovery(t *testing.T) {
	manifest, validators := makeNetwork(t)
	victim := validators[3]
	victim.settings.Crash = &crashSpec{Point: afterInitDurable}
	victim.writeSettings(t)
	victim.start(t)
	event := victim.killAtCommitBoundary(t)

	configuration := manifest.LedgerGenesis()
	readInitialSnapshot := func(path string, initialize bool) utxo.Snapshot {
		t.Helper()
		ledger, err := utxo.Open(path, configuration)
		if err != nil {
			t.Fatal(err)
		}
		defer ledger.Close()
		if initialize {
			if _, err := ledger.InitChain(configuration); err != nil {
				t.Fatal(err)
			}
		}
		state, err := ledger.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	expected := readInitialSnapshot(filepath.Join(t.TempDir(), "reference.db"), true)
	// Inspect a copy so the victim runs the first reopen of its original ledger.
	copiedHome := t.TempDir()
	if err := os.CopyFS(filepath.Join(copiedHome, "data"), os.DirFS(filepath.Join(victim.home, "data"))); err != nil {
		t.Fatal(err)
	}
	crashed := readInitialSnapshot(filepath.Join(copiedHome, "data", "utxo.db"), false)
	if crashed.State != expected.State || !maps.Equal(crashed.UTXOs, expected.UTXOs) ||
		!bytes.Equal(event.AppHash, expected.AppHash[:]) || crashed.Height != 0 || !crashed.Initialized {
		t.Fatal("genesis state was incomplete at the crash boundary")
	}

	victim.settings.Crash = nil
	victim.settings.RecoverGenesis = true
	victim.writeSettings(t)
	victim.start(t)
	var recovered abciapp.StateSnapshot
	wait(t, victim, "read handshaken genesis state", 30*time.Second, func(context.Context) error {
		raw, err := os.ReadFile(filepath.Join(victim.home, recoveryMarker))
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &recovered)
	})
	if recovered.ExecutionHeight != 0 {
		t.Fatal("recovery evidence was captured after block execution")
	}
	checkState(t, recovered, expected)

	for _, n := range validators[:3] {
		n.start(t)
	}
	for _, n := range validators {
		waitHeight(t, n, 3)
	}
	coin := uint64(utxo.AtomicUnitsPerQBTC)
	raw, input, payment, change := signedDevnetTransfer(t, manifest, 10*coin)
	verifier := NewVerifier(manifest)
	height, txID, state := confirmTransfer(t, victim, manifest, verifier, raw)
	if _, exists := state.UTXOs[input]; exists || state.BurnedFees != coin || len(state.UTXOs) != 2 ||
		state.UTXOs[utxo.Outpoint{TxID: txID}] != payment || state.UTXOs[utxo.Outpoint{TxID: txID, Index: 1}] != change {
		t.Fatal("recovered genesis did not produce the expected spend and single fee burn")
	}
	checkState(t, waitState(t, victim, height), state)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	status, err := victim.client.Status(ctx)
	cancel()
	if err != nil || status.ValidatorInfo.VotingPower != 1 {
		t.Fatalf("recovered process did not retain its validator role: %v", err)
	}
	voteHeight := waitForValidatorVote(t, validators[0], verifier, status.ValidatorInfo.Address, height)
	t.Logf("height-zero restart retained genesis AppHash %x and AppVersion %d, finalized height %d, voted at height %d, and burned %d atomic units once",
		expected.AppHash, utxo.AppVersion, height, voteHeight, state.BurnedFees)
}
