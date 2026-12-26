// Package qrecheck supplies local ABCI clients for the experimental QNR2
// throughput lab. It depends on CometBFT v0.40.1 CListMempool.Update holding
// the pool's writer lock until all rechecks and the trailing Flush return.
package qrecheck

import (
	"errors"
	"sync"
	"sync/atomic"

	abcicli "github.com/cometbft/cometbft/abci/client"
	abci "github.com/cometbft/cometbft/abci/types"
)

// Clients gives each connection its own local client and serialization lock.
// Only the mempool connection receives CheckTxAsync calls. Do not rely on
// the order in which CometBFT creates the connections.
type Clients struct {
	app         abci.Application
	unavailable func() bool
	size        atomic.Pointer[func() int]

	stopping  atomic.Bool
	failed    chan struct{}
	faultOnce sync.Once
	fault     error

	mu        sync.Mutex
	started   []*client
	closeOnce sync.Once
	closeErr  error
}

// New requires a synchronous checker that borrows input only through return
// and returns independent responses. unavailable must be safe to call without
// a ledger lock and must stay true after application shutdown or failure.
func New(app abci.Application, unavailable func() bool) *Clients {
	return &Clients{app: app, unavailable: unavailable, failed: make(chan struct{})}
}

// Bind installs the CList size after node construction and before Start.
// Handshake calls that precede binding use ordinary serial checks.
func (c *Clients) Bind(size func() int) {
	if size == nil || !c.size.CompareAndSwap(nil, &size) {
		c.fail(errors.New("invalid QNR2 mempool binding"))
	}
}

func (c *Clients) NewABCIClient() (abcicli.Client, error) {
	if c.stopping.Load() {
		return nil, errors.New("QNR2 client creation after shutdown")
	}
	return &client{Client: abcicli.NewLocalClient(nil, c.app), owner: c}, nil
}

func (w *client) Start() error {
	c := w.owner
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopping.Load() {
		return errors.New("QNR2 client start after shutdown")
	}
	if err := w.Client.Start(); err != nil {
		return err
	}
	c.started = append(c.started, w)
	return nil
}

// The pool panics on an asynchronous client error and ignores the final
// Flush error. A non-nil transport Error at Quit can kill the process.
// Notify the host directly and reject outstanding checks in FIFO order.
func (c *Clients) fail(err error) {
	c.faultOnce.Do(func() {
		c.Shutdown()
		c.fault = err
		close(c.failed)
	})
}

func (c *Clients) Failed() <-chan struct{} { return c.failed }

func (c *Clients) Failure() error {
	select {
	case <-c.failed:
		return c.fault
	default:
		return nil
	}
}

// Shutdown prevents new checks without waiting for a worker or callback.
func (c *Clients) Shutdown() { c.stopping.Store(true) }

// Drain runs after the node stops. The block executor takes this lock
// before dispatching its asynchronous update and releases it after Update.
// The host holds neither a client lock nor a ledger lock while waiting.
func (c *Clients) Drain(pool sync.Locker, proxy interface{ Stop() error }) error {
	c.Shutdown()
	pool.Lock()
	pool.Unlock()
	return errors.Join(proxy.Stop(), c.Close())
}

// Close also handles a constructor that started some clients but returned
// no node. Do not hold the registry lock while joining client work.
func (c *Clients) Close() error {
	c.Shutdown()
	c.closeOnce.Do(func() {
		c.mu.Lock()
		started := c.started
		c.started = nil
		c.mu.Unlock()
		for _, w := range started {
			c.closeErr = errors.Join(c.closeErr, w.Stop())
		}
	})
	return c.closeErr
}
