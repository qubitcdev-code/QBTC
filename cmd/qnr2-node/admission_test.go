package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/mempool"
	"github.com/cometbft/cometbft/proxy"
	"github.com/cometbft/cometbft/rpc/core"
	rpctypes "github.com/cometbft/cometbft/rpc/jsonrpc/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
	"github.com/qubitcdev-code/QBTC/internal/qrecheck"
	bolt "go.etcd.io/bbolt"
)

// Pause at the proposal's cancellation check, inside its pinned read.
// The deadline in the test only guards against a return to serialization.
type proposalGate struct {
	context.Context
	enter func()
}

func (g proposalGate) Err() error {
	g.enter()
	return g.Context.Err()
}

func TestBroadcastDuringProposal(t *testing.T) {
	for _, compact := range []bool{false, true} {
		t.Run(fmt.Sprintf("compact=%v", compact), func(t *testing.T) {
			testBroadcastDuringProposal(t, newAdmissionFixture(t, compact))
		})
		t.Run(fmt.Sprintf("throughput/compact=%v", compact), func(t *testing.T) {
			f, clients := newRecheckFixture(t, compact, 2, nil)
			testBroadcastDuringProposal(t, f)
			if err := clients.Failure(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type admissionFixture struct {
	app       *qledger.Application
	consensus proxy.AppConnConsensus
	pool      *mempool.CListMempool
	rpc       *core.Environment
	request   *abci.RequestFinalizeBlock
	spend     func(uint32, uint64) types.Tx
}

func newAdmissionFixture(t *testing.T, compact bool) *admissionFixture {
	t.Helper()
	f, _ := makeAdmissionFixture(t, compact, 2, false, nil)
	return f
}

func newRecheckFixture(t *testing.T, compact bool, grants int, wrap func(abci.Application) abci.Application) (*admissionFixture, *qrecheck.Clients) {
	t.Helper()
	return makeAdmissionFixture(t, compact, grants, true, wrap)
}

func makeAdmissionFixture(t *testing.T, compact bool, grants int, throughput bool, wrap func(abci.Application) abci.Application) (*admissionFixture, *qrecheck.Clients) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "lab")
	_, err := initializeStorage(root, 28656, grants, compact, compact, compact)
	must(err)
	home := filepath.Join(root, "node0")
	raw, err := os.ReadFile(filepath.Join(home, "config", "genesis.json"))
	must(err)
	doc, _, err := qledger.ParseEngineGenesis(raw)
	must(err)
	chain, err := sm.MakeGenesisState(doc)
	must(err)
	app, err := qledger.OpenApplication(filepath.Join(home, "data", "qnr2.db"), raw)
	must(err)
	t.Cleanup(func() { app.Close() })
	var checks *qrecheck.Clients
	creator := nodeClients(app, compact)
	if throughput {
		var local abci.Application = admission(app, compact)
		if wrap != nil {
			local = wrap(local)
		}
		checks = recheckClients(app, local)
		creator = checks
		t.Cleanup(func() { checks.Close() })
	}
	clients := proxy.NewAppConns(creator, proxy.NopMetrics())
	must(clients.Start())
	t.Cleanup(func() { clients.Stop() })
	consensus := clients.Consensus()
	params := doc.ConsensusParams.ToProto()
	_, err = consensus.InitChain(ctx, &abci.RequestInitChain{
		Time: doc.GenesisTime, ChainId: doc.ChainID, InitialHeight: 1, AppStateBytes: doc.AppState,
		Validators: types.TM2PB.ValidatorUpdates(chain.Validators), ConsensusParams: &params,
	})
	must(err)
	cfg := config.DefaultMempoolConfig()
	pool := mempool.NewCListMempool(cfg, clients.Mempool(), 0)
	if checks != nil {
		checks.Bind(pool.Size)
	}
	rpc := &core.Environment{Mempool: pool, MempoolReactor: mempool.NewReactor(cfg, pool, false), ProxyAppMempool: clients.Mempool()}

	spend := grantSpender(t, root, app)
	req := &abci.RequestFinalizeBlock{
		Height: 1, Hash: bytes.Repeat([]byte{1}, 32), Time: doc.GenesisTime, Txs: [][]byte{spend(0, 8)},
		NextValidatorsHash: chain.Validators.Hash(), ProposerAddress: doc.Validators[0].Address,
	}
	return &admissionFixture{app, consensus, pool, rpc, req, spend}, checks
}

func grantSpender(t *testing.T, root string, app *qledger.Application) func(uint32, uint64) types.Tx {
	t.Helper()
	seed, err := os.ReadFile(filepath.Join(root, "coordinator", "slot0.seed"))
	if err != nil {
		t.Fatal(err)
	}
	_, key := mldsa65.NewKeyFromSeed((*[mldsa65.SeedSize]byte)(seed))
	tip, _ := app.Store().Tip()
	network := tip.NetworkID()
	return func(index uint32, fee uint64) types.Tx {
		t.Helper()
		input := append([]byte("QBTC/QNR2/grant\x00"), network[:]...)
		p := utxo.Outpoint{TxID: sha256.Sum256(binary.LittleEndian.AppendUint32(input, index))}
		coin, err := app.Store().Lookup(p)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := qledger.SignOne(key, network, p, coin, coin.Owner, utxo.AmountFromUint64(fee))
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
}

func (f *admissionFixture) commitAndRecheck(t *testing.T, beforeUpdate func()) {
	t.Helper()
	block, err := f.consensus.FinalizeBlock(t.Context(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	f.pool.Lock()
	defer f.pool.Unlock()
	if err := f.pool.FlushAppConn(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.consensus.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if beforeUpdate != nil {
		beforeUpdate()
	}
	if err := f.pool.Update(1, types.Txs{f.request.Txs[0]}, block.TxResults, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func testBroadcastDuringProposal(t *testing.T, f *admissionFixture) {
	first, stale, other := types.Tx(f.request.Txs[0]), f.spend(0, 16), f.spend(1, 8)
	bad := types.Tx(bytes.Clone(first))
	bad[len(bad)-mldsa65.SignatureSize] ^= 1

	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var workers sync.WaitGroup
	defer workers.Wait()
	defer resume()
	gate := proposalGate{t.Context(), sync.OnceFunc(func() {
		close(entered)
		<-release
	})}
	proposal := make(chan error, 1)
	workers.Go(func() {
		res, err := f.consensus.PrepareProposal(gate, &abci.RequestPrepareProposal{
			Height: 1, Txs: [][]byte{first}, MaxTxBytes: utxo.MaxBlockTxBytes,
		})
		if err == nil && (len(res.Txs) != 1 || !bytes.Equal(res.Txs[0], first)) {
			err = fmt.Errorf("proposal changed during admission")
		}
		proposal <- err
	})
	select {
	case <-entered:
	case err := <-proposal:
		t.Fatal("proposal did not enter the pinned view", err)
	case <-time.After(5 * time.Second):
		t.Fatal("proposal did not start")
	}
	admission := make(chan error, 1)
	workers.Go(func() {
		for i, tx := range []types.Tx{first, bad, stale, other} {
			res, err := f.rpc.BroadcastTxSync(&rpctypes.Context{}, tx)
			if err != nil || !bytes.Equal(res.Hash, tx.Hash()) || (res.Code == 0) != (i != 1) {
				admission <- fmt.Errorf("incorrect synchronous response for %d: %v", i, err)
				return
			}
		}
		admission <- nil
	})
	select {
	case err := <-admission:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("broadcast blocked behind a read-only proposal")
	}
	resume()
	if err := <-proposal; err != nil {
		t.Fatal(err)
	}
	if txs := f.pool.ReapMaxTxs(4); len(txs) != 3 || !bytes.Equal(txs[0], first) ||
		!bytes.Equal(txs[1], stale) || !bytes.Equal(txs[2], other) {
		t.Fatal("wrong admission or FIFO callback order")
	}
	f.commitAndRecheck(t, nil)
	if txs := f.pool.ReapMaxTxs(4); len(txs) != 1 || !bytes.Equal(txs[0], other) {
		t.Fatal("recheck did not remove exactly the stale spend")
	}
}

func TestBroadcastAfterShutdown(t *testing.T) {
	for _, compact := range []bool{false, true} {
		for _, terminal := range []string{"halt", "close"} {
			t.Run(fmt.Sprintf("compact=%v/%s", compact, terminal), func(t *testing.T) {
				testBroadcastAfterShutdown(t, compact, terminal == "halt")
			})
		}
	}
}

func testBroadcastAfterShutdown(t *testing.T, compact, halt bool) {
	f := newAdmissionFixture(t, compact)
	ctx := t.Context()
	queued, fresh := f.spend(1, 8), f.spend(1, 16)
	res, err := f.rpc.BroadcastTxSync(&rpctypes.Context{}, queued)
	if err != nil || res.Code != 0 || f.pool.Size() != 1 {
		t.Fatal("failed to queue the pending spend", err)
	}
	want := bolt.ErrDatabaseNotOpen
	if halt {
		want = utxo.ErrConflictingBlock
	}
	// Simulate an outstanding asynchronous mempool update after a
	// successful commit. Neither spend conflicts with the committed input.
	f.commitAndRecheck(t, func() {
		for _, tx := range []types.Tx{queued, fresh} {
			check, err := f.app.CheckTx(ctx, &abci.RequestCheckTx{Tx: tx})
			if err != nil || check.Code != 0 {
				t.Fatal("invalid control spend", err)
			}
		}
		if halt {
			conflict := *f.request
			conflict.Hash = bytes.Repeat([]byte{2}, 32)
			if _, err := f.consensus.FinalizeBlock(ctx, &conflict); !errors.Is(err, want) {
				t.Fatal("failed to halt on a conflicting decision", err)
			}
		} else if err := f.app.Close(); err != nil {
			t.Fatal(err)
		}
	})
	if f.pool.Size() != 0 || f.pool.SizeBytes() != 0 {
		t.Fatal("recheck retained a pending spend after shutdown")
	}
	res, err = f.rpc.BroadcastTxSync(&rpctypes.Context{}, fresh)
	if err != nil || res.Code == 0 || !bytes.Equal(res.Hash, fresh.Hash()) || f.pool.Size() != 0 {
		t.Fatal("missing rejection for a fresh broadcast after shutdown", err)
	}
	group, err := admission(f.app, compact).RecheckGroup([][]byte{queued, fresh})
	if err != nil || len(group) != 2 || group[0] == nil || group[1] == nil ||
		group[0] == group[1] || group[0].Code == 0 || group[1].Code == 0 {
		t.Fatal("group accepted after shutdown", err)
	}
	for _, kind := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
		check, err := f.app.CheckTx(ctx, &abci.RequestCheckTx{Tx: fresh, Type: kind})
		if !errors.Is(err, want) || check == nil || check.Code == 0 {
			t.Fatal("lost the direct ledger error", err)
		}
	}
	select {
	case <-f.app.Failed():
		if !halt || !errors.Is(f.app.Failure(), want) {
			t.Fatal("changed application shutdown error", f.app.Failure())
		}
	default:
		if halt || f.app.Failure() != nil {
			t.Fatal("lost the application failure signal")
		}
	}
}

type damagedAdmission struct{ abci.BaseApplication }

func (damagedAdmission) CheckTx(context.Context, *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	return nil, bolt.ErrChecksum
}

func (damagedAdmission) RecheckGroup([][]byte) ([]*abci.ResponseCheckTx, error) {
	return nil, bolt.ErrChecksum
}

func TestAdmissionPropagatesReadErrors(t *testing.T) {
	for _, failure := range []error{nil, utxo.ErrConflictingBlock} {
		app := admissionApp{damagedAdmission{}, func() error { return failure }}
		if res, err := app.RecheckGroup([][]byte{nil, nil}); res != nil || !errors.Is(err, bolt.ErrChecksum) {
			t.Fatal("hidden group read error", err)
		}
		for _, kind := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
			res, err := app.CheckTx(t.Context(), &abci.RequestCheckTx{Type: kind})
			if res != nil || !errors.Is(err, bolt.ErrChecksum) {
				t.Fatal("hidden database error", err)
			}
		}
	}
}
