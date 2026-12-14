package nativelab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	db "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/consensus"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/mempool"
	pb "github.com/cometbft/cometbft/proto/tendermint/state"
	"github.com/cometbft/cometbft/proxy"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

type interruption struct {
	Point               string
	Height              int64
	Request, Response   []byte
	Block, App, Results []byte
}

type cutApp struct {
	abci.Application
	home      string
	event     interruption
	applied   int
	committed bool
}

func (c *cutApp) stop(point string) {
	if c.event.Point != point {
		return
	}
	raw, err := json.Marshal(c.event)
	if err != nil {
		panic(err)
	}
	if err = os.WriteFile(filepath.Join(c.home, "cut.json"), raw, 0600); err != nil {
		panic(err)
	}
	if err = syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
		panic(err)
	}
	select {}
}

func (c *cutApp) FinalizeBlock(ctx context.Context, r *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	res, err := c.Application.FinalizeBlock(ctx, r)
	if err != nil {
		return nil, err
	}
	c.applied++
	if c.event.Height == r.Height {
		c.event.Request, err = r.Marshal()
		if err != nil {
			return nil, err
		}
		c.event.Response, err = res.Marshal()
		if err != nil {
			return nil, err
		}
		c.event.Block, c.event.App, c.event.Results = r.Hash, res.AppHash, sm.TxResultsHash(res.TxResults)
		c.stop("finalize")
	}
	return res, nil
}

func (c *cutApp) Commit(ctx context.Context, r *abci.RequestCommit) (*abci.ResponseCommit, error) {
	res, err := c.Application.Commit(ctx, r)
	if err == nil && c.event.Request != nil {
		c.committed = true
		c.stop("commit")
	}
	return res, err
}

type cutDB struct {
	db.DB
	hook *cutApp
}
type cutBatch struct {
	db.Batch
	hook    *cutApp
	matched bool
}

func (d *cutDB) NewBatch() db.Batch { return &cutBatch{Batch: d.DB.NewBatch(), hook: d.hook} }

func (b *cutBatch) Set(k, v []byte) error {
	if bytes.Equal(k, []byte("stateKey")) && b.hook.committed {
		var state pb.State
		if err := state.Unmarshal(v); err != nil {
			return err
		}
		e := b.hook.event
		b.matched = state.LastBlockHeight == e.Height && bytes.Equal(state.LastBlockID.Hash, e.Block) && bytes.Equal(state.AppHash, e.App) && bytes.Equal(state.LastResultsHash, e.Results)
	}
	return b.Batch.Set(k, v)
}

func (b *cutBatch) WriteSync() error {
	if b.matched {
		b.hook.stop("engine")
	}
	return b.Batch.WriteSync()
}

type rig struct {
	app     *Application
	hook    *cutApp
	history sm.Store
	blocks  *store.BlockStore
	proxy   proxy.AppConns
	exec    *sm.BlockExecutor
}

func openRig(t *testing.T, home string, event interruption) *rig {
	t.Helper()
	a := application(t, filepath.Join(home, "application"))
	hook := &cutApp{Application: a, home: home, event: event}
	stateDB, err := db.NewGoLevelDB("state", home)
	must(t, err)
	blockDB, err := db.NewGoLevelDB("blocks", home)
	must(t, err)
	history := sm.NewStore(&cutDB{DB: stateDB, hook: hook}, sm.StoreOptions{})
	blocks := store.NewBlockStore(blockDB)
	conns := proxy.NewAppConns(proxy.NewLocalClientCreator(hook), proxy.NopMetrics())
	must(t, conns.Start())
	t.Cleanup(func() { must(t, conns.Stop()); must(t, history.Close()); must(t, blocks.Close()); must(t, a.Close()) })
	executor := sm.NewBlockExecutor(history, log.NewNopLogger(), conns.Consensus(), &mempool.NopMempool{}, sm.EmptyEvidencePool{}, blocks)
	return &rig{a, hook, history, blocks, conns, executor}
}

func (r *rig) advance(t *testing.T, chain sm.State, prev *types.Commit) (sm.State, *types.Commit) {
	t.Helper()
	b, parts, commit := signedFixtureBlock(t, chain, prev)
	v := finality.Verifier{ChainID: chain.ChainID, AppVersion: AppVersion, Validators: chain.Validators}
	must(t, v.VerifyBlock(b.Height, &types.SignedHeader{Header: &b.Header, Commit: commit}, b))
	if !b.LastBlockID.Equals(chain.LastBlockID) || !bytes.Equal(b.AppHash, chain.AppHash) || !bytes.Equal(b.LastResultsHash, chain.LastResultsHash) {
		t.Fatal("invalid successor")
	}
	accepted, err := r.exec.ProcessProposal(b, chain)
	must(t, err)
	if !accepted {
		t.Fatal("proposal rejected")
	}
	r.blocks.SaveBlock(b, parts, commit)
	next, err := r.exec.ApplyBlock(chain, commit.BlockID, b)
	must(t, err)
	return next, commit
}

func TestNativeEngineCrashChild(t *testing.T) {
	home := os.Getenv("QNR1_CRASH_HOME")
	if home == "" {
		t.Skip("recovery subprocess only")
	}
	raw, err := os.ReadFile(filepath.Join(home, "target.json"))
	must(t, err)
	var target interruption
	must(t, json.Unmarshal(raw, &target))
	if target.Height != 2 && target.Height != 3 {
		t.Fatal("invalid target")
	}
	r := openRig(t, home, target)
	chain, err := sm.MakeGenesisState(r.app.doc)
	must(t, err)
	_, init := profile(t)
	first, err := r.app.InitChain(t.Context(), init)
	must(t, err)
	chain.Version.Consensus.App = AppVersion
	chain.AppHash = first.AppHash
	chain.LastResultsHash = sm.TxResultsHash(nil)
	must(t, r.history.Save(chain))
	prev := &types.Commit{}
	for chain.LastBlockHeight < target.Height {
		chain, prev = r.advance(t, chain, prev)
	}
	t.Fatal("missed interruption")
}

func interrupt(t *testing.T, home string, height int64, point string) interruption {
	t.Helper()
	raw, err := json.Marshal(interruption{Point: point, Height: height})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(home, "target.json"), raw, 0600))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeEngineCrashChild$")
	cmd.Env = append(os.Environ(), "QNR1_CRASH_HOME="+home)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected SIGKILL: %v %s", err, out)
	}
	raw, err = os.ReadFile(filepath.Join(home, "cut.json"))
	must(t, err)
	var event interruption
	must(t, json.Unmarshal(raw, &event))
	if event.Height != height || event.Point != point {
		t.Fatal("wrong cut")
	}
	return event
}

// CometBFT replays through a mock application after durable application
// commit. Verify its saved response against the signed decision first.
func checkSaved(c checkpoint, saved *abci.ResponseFinalizeBlock, event interruption) error {
	if saved == nil {
		return errStore
	}
	raw, err := saved.Marshal()
	if err != nil || !bytes.Equal(raw, c.response) || !bytes.Equal(c.request, event.Request) || !bytes.Equal(raw, event.Response) {
		return errStore
	}
	return nil
}

func TestNativeEngineRecovery(t *testing.T) {
	for _, height := range []int64{2, 3} {
		for _, point := range []string{"finalize", "commit", "engine"} {
			t.Run(fmt.Sprintf("h%d/%s", height, point), func(t *testing.T) {
				home := t.TempDir()
				event := interrupt(t, home, height, point)
				r := openRig(t, home, interruption{})
				chain, err := r.history.Load()
				must(t, err)
				state, err := r.app.store.Snapshot()
				must(t, err)
				expected, real := height, 0
				if point == "finalize" {
					expected--
					real = 1
				}
				if chain.LastBlockHeight != height-1 || state.Height() != expected || r.blocks.Height() != height {
					t.Fatalf("unexpected heights engine=%d app=%d blocks=%d", chain.LastBlockHeight, state.Height(), r.blocks.Height())
				}
				b := r.blocks.LoadBlock(height)
				commit := r.blocks.LoadSeenCommit(height)
				if b == nil || commit == nil {
					t.Fatal("missing signed block")
				}
				verifier := finality.Verifier{ChainID: r.app.doc.ChainID, AppVersion: AppVersion, Validators: chain.Validators}
				must(t, verifier.VerifyBlock(height, &types.SignedHeader{Header: &b.Header, Commit: commit}, b))
				must(t, r.exec.ValidateBlock(chain, b))
				if !bytes.Equal(event.Block, b.Hash()) || !chain.LastBlockID.Equals(b.LastBlockID) {
					t.Fatal("decision mismatch")
				}
				req := &abci.RequestFinalizeBlock{Txs: b.Txs.ToSliceOfBytes(), Hash: b.Hash(), Time: b.Time, Height: b.Height, DecidedLastCommit: sm.BuildLastCommitInfo(b, chain.LastValidators, 1), NextValidatorsHash: b.NextValidatorsHash, ProposerAddress: b.ProposerAddress, Misbehavior: b.Evidence.Evidence.ToABCI()}
				encoded, err := req.Marshal()
				must(t, err)
				if !bytes.Equal(encoded, event.Request) {
					t.Fatal("wrong interrupted request")
				}
				if real == 0 {
					saved, err := r.history.LoadLastFinalizeBlockResponse(height)
					must(t, err)
					must(t, checkSaved(r.app.store.durable, saved, event))
					saved.AppHash[0] ^= 1
					if checkSaved(r.app.store.durable, saved, event) == nil || checkSaved(r.app.store.durable, nil, event) == nil {
						t.Fatal("accepted inconsistent saved response")
					}
				} else {
					if _, err := r.history.LoadLastFinalizeBlockResponse(height); err == nil {
						t.Fatal("premature engine response")
					}
				}
				hand := consensus.NewHandshaker(r.history, chain, r.blocks, r.app.doc)
				must(t, hand.HandshakeWithContext(t.Context(), r.proxy))
				if hand.NBlocks() != 1 || r.hook.applied != real {
					t.Fatal("unexpected real application replay count", r.hook.applied)
				}
				chain, err = r.history.Load()
				must(t, err)
				if chain.LastBlockHeight != height || !chain.LastBlockID.Equals(commit.BlockID) || !bytes.Equal(chain.AppHash, event.App) || !bytes.Equal(chain.LastResultsHash, event.Results) {
					t.Fatal("wrong recovered commitments")
				}
				saved, err := r.history.LoadLastFinalizeBlockResponse(height)
				must(t, err)
				must(t, checkSaved(r.app.store.durable, saved, event))
				for chain.LastBlockHeight < 4 {
					chain, commit = r.advance(t, chain, commit)
				}
				final, err := r.app.store.Snapshot()
				must(t, err)
				hash := final.AppHash()
				if !bytes.Equal(hash[:], chain.AppHash) || final.Totals().Burned.String() != "3" || final.Height() != 4 {
					t.Fatal("wrong final ledger")
				}
				for i, a := range final.Totals().Rewards {
					want := "475334331155161"
					if i == 3 {
						want = "0"
					}
					if a.String() != want {
						t.Fatal("wrong reward", i, a)
					}
				}
				t.Logf("SIGKILL height=%d point=%s durable=%d real_replays=%d block=%x app=%x results=%x final=%x fees=%s", height, point, expected, real, event.Block, event.App, event.Results, hash, final.Totals().Burned)
			})
		}
	}
}
