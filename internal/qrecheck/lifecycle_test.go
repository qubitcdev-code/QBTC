package qrecheck

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	abcicli "github.com/cometbft/cometbft/abci/client"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/mempool"
	"github.com/cometbft/cometbft/proxy"
	"github.com/cometbft/cometbft/types"
)

type lifecycleApp struct {
	abci.BaseApplication
	pause func(byte)
	calls atomic.Int32
	live  atomic.Int32
}

func (a *lifecycleApp) CheckTx(_ context.Context, r *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	a.calls.Add(1)
	a.live.Add(1)
	defer a.live.Add(-1)
	if a.pause != nil && r.Type == abci.CheckTxType_Recheck {
		a.pause(r.Tx[0])
	}
	return &abci.ResponseCheckTx{}, nil
}

type lifecycleConn struct {
	proxy.AppConnMempool
	observe func(byte, *abcicli.ReqRes)
}

func (c lifecycleConn) CheckTxAsync(ctx context.Context, req *abci.RequestCheckTx) (*abcicli.ReqRes, error) {
	rr, err := c.AppConnMempool.CheckTxAsync(ctx, req)
	if err == nil && req.Type == abci.CheckTxType_Recheck {
		c.observe(req.Tx[0], rr)
	}
	return rr, err
}

type lifecycleBarrier struct {
	sync.Locker
	enter chan struct{}
}

func (b lifecycleBarrier) Lock() {
	close(b.enter)
	b.Locker.Lock()
}

func TestLifecycleDrainDuringCListUpdate(t *testing.T) {
	for _, stage := range []string{"dispatched", "partial", "running", "tail"} {
		t.Run(stage, func(t *testing.T) { testLifecycleDrain(t, stage) })
	}
}

func testLifecycleDrain(t *testing.T, stage string) {
	const n = 37
	paused, release := make(chan struct{}, 2), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	pause := func() {
		paused <- struct{}{}
		<-release
	}
	app := &lifecycleApp{pause: func(id byte) {
		if stage == "running" && (id == 1 || id == 9) {
			pause()
		}
	}}
	c := New(app, func() bool { return false })
	defer c.Close()
	conns := proxy.NewAppConns(c, proxy.NopMetrics())
	if err := conns.Start(); err != nil {
		t.Fatal(err)
	}
	defer resume()

	// Only the first two full groups in the tail case were published
	// before shutdown. An in-flight successful check must still be rejected.
	published := 0
	if stage == "tail" {
		published = 32
	}
	var posts, handles int
	record := func(count *int, id byte, res *abci.ResponseCheckTx) {
		*count++
		if int(id) != *count || res == nil || (res.Code == 0) != (*count <= published) {
			t.Errorf("delivery %d for tx %d: unexpected response %v", *count, id, res)
		}
	}
	conn := lifecycleConn{conns.Mempool(), func(id byte, rr *abcicli.ReqRes) {
		// CList uses the global callback for rechecks. Observe the handle
		// separately, including those returned before a group is complete.
		rr.SetCallback(func(r *abci.Response) { record(&handles, id, r.GetCheckTx()) })
		if stage == "partial" && id == 15 || stage == "tail" && id == 35 {
			pause()
		}
	}}
	pool := mempool.NewCListMempool(config.DefaultMempoolConfig(), conn, 0)
	c.Bind(pool.Size)
	for i := range n + 1 {
		if err := pool.CheckTx(types.Tx{byte(i)}, nil, mempool.TxInfo{}); err != nil {
			t.Fatal(err)
		}
	}
	if pool.Size() != n+1 {
		t.Fatal("missing initial admissions")
	}
	post := func(tx types.Tx, res *abci.ResponseCheckTx) error {
		record(&posts, tx[0], res)
		return nil
	}
	updated, drained := make(chan error, 1), make(chan error, 1)
	// Commit owns the writer lock before dispatching the asynchronous update.
	pool.Lock()
	if err := pool.FlushAppConn(); err != nil {
		pool.Unlock()
		t.Fatal(err)
	}
	go func() {
		defer pool.Unlock()
		if stage == "dispatched" {
			pause()
		}
		updated <- pool.Update(1, types.Txs{{0}}, []*abci.ExecTxResult{{}}, nil, post)
	}()
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case err := <-updated:
			t.Fatal("update escaped the pause", err)
		case err := <-drained:
			t.Fatal("drain skipped the pool barrier", err)
		case <-time.After(5 * time.Second):
			t.Fatal("lifecycle checkpoint timed out")
		}
	}
	wait(paused)
	if stage == "running" {
		wait(paused)
	}
	barrier := lifecycleBarrier{pool, make(chan struct{})}
	go func() {
		c.Shutdown()
		drained <- c.Drain(barrier, conns)
	}()
	wait(barrier.enter)
	if !conns.IsRunning() {
		t.Fatal("proxy stopped before the pool barrier")
	}
	// Both workers, if present, are in their first CheckTx. No subsequent
	// checks may enter the application once Shutdown has returned.
	calls := app.calls.Load()
	resume()
	for _, done := range []<-chan error{updated, drained} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("shutdown failed to join the update")
		}
	}
	if posts != n || handles != n || pool.Size() != published || conns.IsRunning() || app.live.Load() != 0 {
		t.Fatalf("posts=%d handles=%d survivors=%d proxy=%t active=%d", posts, handles, pool.Size(), conns.IsRunning(), app.live.Load())
	}
	if app.calls.Load() != calls {
		t.Fatal("another application check started after shutdown")
	}
	// The next admission also invokes the post-check from the last update.
	req := &abci.RequestCheckTx{Tx: []byte{n + 1}}
	if res, err := conns.Mempool().CheckTx(t.Context(), req); err != nil || res == nil || res.Code == 0 {
		t.Fatal("late direct check was not rejected", err)
	}
	rejected := 0
	err := pool.CheckTx(req.Tx, func(res *abci.ResponseCheckTx) {
		if res != nil && res.Code != 0 {
			rejected++
		}
	}, mempool.TxInfo{})
	if err != nil || rejected != 1 || posts != n+1 {
		t.Fatal("late admission callback mismatch", err, rejected, posts)
	}
	survivors := published
	published, posts, handles = 0, 0, 0
	pool.Lock()
	err = pool.Update(2, nil, nil, nil, post)
	pool.Unlock()
	if err != nil || posts != survivors || handles != survivors || pool.Size() != 0 || pool.SizeBytes() != 0 || app.calls.Load() != calls {
		t.Fatal("late rechecks leaked work or callbacks", err, posts, handles)
	}
	if c.Failure() != nil {
		t.Fatal(c.Failure())
	}
}

func TestLifecycleCloseBeforePoolBinding(t *testing.T) {
	app := new(lifecycleApp)
	c := New(app, func() bool { return false })
	defer c.Close()
	// A node constructor can fail before it gives the host an AppConns.
	var started []abcicli.Client
	for range 3 {
		client, err := c.NewABCIClient()
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Start(); err != nil {
			t.Fatal(err)
		}
		started = append(started, client)
	}
	client := started[2]
	completed := 0
	client.SetResponseCallback(func(_ *abci.Request, _ *abci.Response) { completed++ })
	for i := range 37 {
		req := &abci.RequestCheckTx{Tx: []byte{byte(i)}, Type: abci.CheckTxType_Recheck}
		rr, err := client.CheckTxAsync(t.Context(), req)
		if err != nil || rr == nil || rr.Response == nil || completed != i+1 {
			t.Fatal("unbound client did not check synchronously", i, err)
		}
		if res := rr.Response.GetCheckTx(); res == nil || res.Code != 0 {
			t.Fatal("unbound check was rejected", i)
		}
	}
	if err := client.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, cl := range started {
		select {
		case <-cl.Quit():
		default:
			t.Fatal("partially constructed client still running")
		}
	}
	select {
	case <-c.Failed():
		t.Fatal("normal close reported failure", c.Failure())
	default:
	}
}
