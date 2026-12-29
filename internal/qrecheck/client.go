package qrecheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"

	abcicli "github.com/cometbft/cometbft/abci/client"
	abci "github.com/cometbft/cometbft/abci/types"
)

const (
	serialLimit   = 32
	groupLimit    = 16
	workspaceSize = 256 << 10
)

type job struct {
	ctx      context.Context
	original abci.RequestCheckTx
	snapshot []byte
	handle   *abcicli.ReqRes
	result   *abci.ResponseCheckTx
	err      error
}

// GroupChecker opts into synchronous local rechecks of one to eight
// entries within the workspace limit. Each half runs independently.
// Check each entry against committed state, without retaining input,
// sharing a transaction across calls or invoking callbacks. A wrapper
// intercepting CheckTx must also intercept RecheckGroup or embed only
// abci.Application to keep the per-entry path.
type GroupChecker interface {
	RecheckGroup(txs [][]byte) ([]*abci.ResponseCheckTx, error)
}

type client struct {
	abcicli.Client
	owner *Clients

	// The local CList callback is synchronous and never calls back into
	// this client. New requests register their own callback after return.
	mu                     sync.Mutex
	stopped                bool
	callback, passCallback abcicli.Callback
	active, grouped        bool
	remaining              int

	jobs        [groupLimit]job
	workspace   []byte
	count, used int
}

func (w *client) SetResponseCallback(cb abcicli.Callback) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.callback = cb
}

func (w *client) unavailable() bool {
	return w.stopped || w.owner.stopping.Load() || w.owner.unavailable()
}

func denied() *abci.ResponseCheckTx {
	return &abci.ResponseCheckTx{Code: 1}
}

// Direct RPC checks serialize with a running group and have no pool callback.
func (w *client) CheckTx(ctx context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.unavailable() {
		return denied(), nil
	}
	res, err := w.Client.CheckTx(ctx, req)
	if err := w.checkResult(res, err, 0); err != nil {
		return nil, err
	}
	if w.unavailable() {
		return denied(), nil
	}
	return res, nil
}

func (w *client) CheckTxAsync(ctx context.Context, req *abci.RequestCheckTx) (*abcicli.ReqRes, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if req == nil {
		req = &abci.RequestCheckTx{}
		w.owner.fail(errors.New("missing QNR2 check request"))
	}
	handle := abcicli.NewReqRes(abci.ToRequestCheckTx(req))
	if !w.unavailable() {
		if req.Type == abci.CheckTxType_Recheck {
			w.advance()
		} else if w.active {
			w.owner.fail(errors.New("admission during QNR2 recheck"))
		}
	}
	n := len(req.Tx)
	// The current request does not yet belong to the pending group.
	if w.count != 0 && n > workspaceSize-w.used && !w.unavailable() {
		w.drain()
	}
	if w.unavailable() {
		w.publish()
		w.respond(handle, handle.Request, denied())
	} else if !w.grouped || n > workspaceSize {
		res, err := w.Client.CheckTx(ctx, req)
		w.checkResult(res, err, 0)
		w.respond(handle, handle.Request, res)
	} else {
		w.enqueue(ctx, req, handle)
	}
	return handle, nil
}

// Read the queue length once after committed entries have been evicted.
// Rejected responses can remove entries before the pass ends.
func (w *client) advance() {
	if !w.active {
		w.active, w.passCallback = true, w.callback
		w.remaining = -1
		if size := w.owner.size.Load(); size != nil {
			w.remaining = (*size)()
			if w.remaining <= 0 {
				w.owner.fail(errors.New("empty QNR2 recheck queue"))
				return
			}
			w.grouped = w.remaining > serialLimit
		}
	}
	if w.remaining == 0 {
		w.owner.fail(errors.New("QNR2 recheck exceeded initial queue length"))
	} else if w.remaining > 0 {
		w.remaining--
	}
}

func (w *client) enqueue(ctx context.Context, req *abci.RequestCheckTx, handle *abcicli.ReqRes) {
	if w.workspace == nil {
		w.workspace = make([]byte, workspaceSize)
	}
	end := w.used + len(req.Tx)
	raw := w.workspace[w.used:end:end]
	copy(raw, req.Tx)
	if req.Tx == nil {
		raw = nil
	}
	w.jobs[w.count] = job{ctx: ctx, original: *req, snapshot: raw, handle: handle}
	w.used = end
	w.count++
	if w.count == groupLimit || w.remaining == 0 {
		w.drain()
	}
}

func (w *client) check(jobs []job) {
	// A three-entry tail splits into one and two. Both halves must report
	// read errors through the same interface before any result is sent.
	if app, ok := w.owner.app.(GroupChecker); ok && len(jobs) > 0 && !w.unavailable() {
		txs := make([][]byte, len(jobs))
		for i := range jobs {
			txs[i] = jobs[i].snapshot
		}
		results, err := app.RecheckGroup(txs)
		if err == nil && len(results) != len(jobs) {
			err = errors.New("wrong QNR2 recheck result count")
		}
		if err != nil {
			// Record the error at the start of this half. The caller joins
			// both halves before selecting the first failure in FIFO order.
			jobs[0].err = err
			for i := range jobs {
				jobs[i].result = denied()
			}
			return
		}
		for i := range jobs {
			jobs[i].result = results[i]
		}
		return
	}
	for i := range jobs {
		j := &jobs[i]
		if w.unavailable() {
			j.result = denied()
			continue
		}
		// Each call opens an independent pinned view. A surrounding
		// ledger read lock could deadlock with a waiting writer.
		req := abci.RequestCheckTx{Tx: j.snapshot, Type: j.original.Type}
		j.result, j.err = w.owner.app.CheckTx(j.ctx, &req)
	}
}

func (w *client) checkResult(res *abci.ResponseCheckTx, err error, index int) error {
	if err == nil && res == nil {
		err = errors.New("missing QNR2 check result")
	}
	if err != nil {
		w.owner.fail(fmt.Errorf("QNR2 check %d: %w", index, err))
	}
	return err
}

func (w *client) drain() {
	mid := w.count / 2
	var workers sync.WaitGroup
	if mid > 0 {
		workers.Go(func() { w.check(w.jobs[:mid]) })
	}
	w.check(w.jobs[mid:w.count])
	workers.Wait()
	// Choose the first error in submission order. Never deliver a success
	// from a group containing an application error or missing response.
	for i := range w.count {
		w.checkResult(w.jobs[i].result, w.jobs[i].err, i)
	}
	w.publish()
}

func (w *client) publish() {
	for i := range w.count {
		j := &w.jobs[i]
		// CList keeps its transactions immutable. Never expose the reusable
		// workspace to a caller, even if a direct caller changed its input.
		stable := j.original
		if !bytes.Equal(stable.Tx, j.snapshot) {
			stable.Tx = bytes.Clone(j.snapshot)
		}
		w.respond(j.handle, abci.ToRequestCheckTx(&stable), j.result)
		*j = job{}
	}
	clear(w.workspace[:w.used])
	w.count, w.used = 0, 0
}

func (w *client) respond(h *abcicli.ReqRes, req *abci.Request, res *abci.ResponseCheckTx) {
	if w.unavailable() {
		res = denied()
	}
	cb := w.callback
	if w.active {
		cb = w.passCallback
	}
	h.Response = abci.ToResponseCheckTx(res)
	if cb != nil {
		cb(req, h.Response)
	}
	h.Done()
	h.InvokeCallback()
}

func (w *client) Flush(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if (w.remaining > 0 || w.count != 0) && !w.unavailable() {
		w.owner.fail(errors.New("incomplete QNR2 recheck queue"))
	}
	w.publish()
	w.active, w.grouped, w.remaining, w.passCallback = false, false, 0, nil
	return w.Client.Flush(ctx)
}

func (w *client) Stop() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return nil
	}
	w.stopped = true
	w.publish()
	w.workspace = nil
	return w.Client.Stop()
}
