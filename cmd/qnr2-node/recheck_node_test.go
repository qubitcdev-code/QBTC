//go:build devnet_integration

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	abcicli "github.com/cometbft/cometbft/abci/client"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/mempool"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/proxy"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func TestThroughputProxyLifecycle(t *testing.T) {
	// An unstarted CometBFT node can leave its own services running.
	// Isolate the failed listener and bound each scenario independently.
	const key = "QNR2_TEST_PROXY_CASE"
	if scenario := os.Getenv(key); scenario != "" {
		testThroughputProxy(t, scenario)
		return
	}
	for _, scenario := range []string{"handshake", "start", "cancel", "fault", "group-cancel", "group-fault"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestThroughputProxyLifecycle$", "-test.timeout=35s")
			cmd.Env = append(os.Environ(), key+"="+scenario)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("observer %s: %v\n%s", scenario, err, out)
			}
		})
	}
}

type observedClients struct {
	proxy.ClientCreator
	all []abcicli.Client
}

func (c *observedClients) NewABCIClient() (abcicli.Client, error) {
	cl, err := c.ClientCreator.NewABCIClient()
	if err == nil {
		c.all = append(c.all, cl)
	}
	return cl, err
}

func testThroughputProxy(t *testing.T, scenario string) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base, release := reservePorts(t)
	root := filepath.Join(t.TempDir(), "lab")
	_, err := initializeStorage(root, base, recheckSurvivors, true, true, true)
	must(err)
	network := labNetwork{throughput: true}
	home := filepath.Join(root, "node4")
	h, err := network.openHome(home)
	must(err)
	defer h.lock.Close()
	h.config.P2P.PersistentPeers = ""
	app, err := h.openApplication("", false)
	must(err)
	defer app.Close()
	peer, err := p2p.LoadNodeKey(h.config.NodeKeyFile())
	must(err)
	signer, err := loadSigner(home, h.id, h.doc, peer.PubKey())
	must(err)
	entered, releaseChecks := make(chan struct{}, 2), make(chan struct{})
	resume := sync.OnceFunc(func() { close(releaseChecks) })
	local := admission(app, false)
	grouped := strings.HasPrefix(scenario, "group-")
	scenario = strings.TrimPrefix(scenario, "group-")
	before := func() error {
		if scenario == "fault" {
			return bolt.ErrChecksum
		}
		// Wait inside the first check on each half until the node stops.
		select {
		case <-releaseChecks:
		default:
			entered <- struct{}{}
			<-releaseChecks
		}
		return nil
	}
	var hook abci.Application = recheckAdmissionHook{local, func(ctx context.Context, next abci.Application, r *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
		if err := before(); err != nil {
			return nil, err
		}
		return next.CheckTx(ctx, r)
	}}
	if grouped {
		hook = recheckGroupHook{local, func(txs [][]byte) ([]*abci.ResponseCheckTx, error) {
			if len(txs) != 8 {
				return nil, errors.New("expected a full worker batch")
			}
			if err := before(); err != nil {
				return nil, err
			}
			return local.RecheckGroup(txs)
		}}
	}
	checks := recheckClients(app, hook)
	defer checks.Close()
	defer resume()
	if scenario == "handshake" {
		if _, err := app.FinalizeBlock(t.Context(), nil); !errors.Is(err, utxo.ErrUninitialized) {
			t.Fatal("failed to halt before handshake", err)
		}
	}
	creator := &observedClients{ClientCreator: checks}
	instance, err := node.NewNodeWithContext(t.Context(), h.config, signer, peer, creator,
		func() (*types.GenesisDoc, error) { return h.doc, nil }, network.databaseProvider(h.id),
		node.DefaultMetricsProvider(h.config.Instrumentation), log.NewNopLogger())
	verifyClosed := func() {
		t.Helper()
		if len(creator.all) != 4 {
			t.Fatal("incomplete proxy setup")
		}
		for _, cl := range creator.all {
			select {
			case <-cl.Quit():
			default:
				t.Fatal("open client after node exit")
			}
		}
		must(app.Close())
		reopened, err := h.openApplication("", false)
		must(err)
		must(reopened.Close())
	}
	if scenario == "handshake" {
		if err == nil || instance != nil || !strings.Contains(err.Error(), "error calling Info") {
			t.Fatal("unexpected handshake outcome", err)
		}
		if !errors.Is(constructionError(err, app, checks), utxo.ErrUninitialized) {
			t.Fatal("lost original handshake failure")
		}
		verifyClosed()
		return
	}
	must(err)
	addr := fmt.Sprintf("127.0.0.1:%d", base+9)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	if scenario != "start" {
		release()
	}
	stopped := make(chan error, 1)
	go func() { stopped <- runInstance(ctx, instance, app, h.doc.ChainID, checks) }()
	if scenario != "start" {
		remote, err := rpc.New("http://"+addr, "/websocket")
		must(err)
		for {
			if status, err := remote.Status(ctx); err == nil && status.NodeInfo.Network == h.doc.ChainID {
				break
			}
			select {
			case err := <-stopped:
				t.Fatal("early node exit", err)
			case <-ctx.Done():
				t.Fatal("RPC did not start")
			case <-time.After(20 * time.Millisecond):
			}
		}
		pool := instance.Mempool()
		spend := grantSpender(t, root, app)
		for i := range recheckSurvivors {
			must(pool.CheckTx(spend(uint32(i), 8), nil, mempool.TxInfo{}))
		}
		if pool.Size() != recheckSurvivors {
			t.Fatal("incomplete observer queue")
		}
		// One disconnected observer cannot commit. Drive its real locked
		// mempool update at a fixed application state to isolate teardown.
		updated := make(chan error, 1)
		pool.Lock()
		go func() {
			defer pool.Unlock()
			updated <- pool.Update(1, nil, nil, nil, nil)
		}()
		if scenario == "cancel" {
			for range 2 {
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("both workers did not enter")
				}
			}
			cancel()
			deadline := time.After(5 * time.Second)
			for instance.IsRunning() {
				select {
				case <-deadline:
					t.Fatal("stop did not begin")
				case <-time.After(5 * time.Millisecond):
				}
			}
			if !instance.ProxyApp().IsRunning() || app.Closed() {
				t.Fatal("proxy or ledger closed before worker release")
			}
			resume()
		}
		must(<-updated)
		if pool.Size() != 0 {
			t.Fatal("published checks survived termination")
		}
	}
	err = <-stopped
	switch scenario {
	case "start":
		if err == nil || !strings.Contains(err.Error(), "failed to listen on "+addr) {
			t.Fatal("wrong start failure", err)
		}
	case "cancel":
		must(err)
	case "fault":
		if !errors.Is(err, bolt.ErrChecksum) || ctx.Err() != nil {
			t.Fatal("lost internal client failure", err)
		}
	default:
		t.Fatal("unknown lifecycle case")
	}
	if instance.ProxyApp().IsRunning() || instance.IsRunning() || app.Closed() {
		t.Fatal("invalid teardown order")
	}
	verifyClosed()
}
