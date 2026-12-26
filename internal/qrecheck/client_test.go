package qrecheck

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	abcicli "github.com/cometbft/cometbft/abci/client"
	abci "github.com/cometbft/cometbft/abci/types"
)

func startChecks(t *testing.T, app abci.Application, size func() int) (*Clients, abcicli.Client) {
	t.Helper()
	owner := New(app, func() bool { return false })
	owner.Bind(size)
	t.Cleanup(func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	})
	cl, err := owner.NewABCIClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Start(); err != nil {
		t.Fatal(err)
	}
	return owner, cl
}

func payload(id int) []byte {
	sizes := [...]int{1 << 17, 1 << 17, 15, 256 << 10, 256<<10 + 1, 53, 7001, 490}
	return bytes.Repeat([]byte{byte(id)}, sizes[id%len(sizes)])
}

type frozenChecks struct {
	abci.BaseApplication
	seen [70]atomic.Int32
}

func (a *frozenChecks) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	id := int(req.Tx[0])
	if id >= len(a.seen) || req.Type != abci.CheckTxType_Recheck || !bytes.Equal(req.Tx, payload(id)) || a.seen[id].Add(1) != 1 {
		return nil, errors.New("repeated or mutated recheck")
	}
	return &abci.ResponseCheckTx{}, nil
}

func TestSnapshotAndCallbackLifetime(t *testing.T) {
	app := new(frozenChecks)
	sizes := 0
	owner, cl := startChecks(t, app, func() int { sizes++; return 35 })
	var kept []*abci.Request
	var handles []*abcicli.ReqRes
	callback := func(pass int) abcicli.Callback {
		return func(req *abci.Request, res *abci.Response) {
			i := len(kept)
			if i/35 != pass || res.GetCheckTx().Code != 0 || !bytes.Equal(req.GetCheckTx().Tx, payload(i)) {
				t.Fatalf("changed binding, ordering or bytes at %d", i)
			}
			kept = append(kept, req)
		}
	}
	cl.SetResponseCallback(callback(0))
	for i := range 70 {
		req := &abci.RequestCheckTx{Type: abci.CheckTxType_Recheck, Tx: payload(i)}
		rr, err := cl.CheckTxAsync(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, rr)
		if i == 0 {
			if len(kept) != 0 || app.seen[0].Load() != 0 {
				t.Fatal("partial first group already checked")
			}
			cl.SetResponseCallback(callback(1))
			// A direct caller reuses its own input after queueing it.
			// The real CList keeps its public transaction bytes immutable.
			req.Tx[0] ^= 1
			req.Type = abci.CheckTxType_New
		}
		if i%35 == 34 {
			if len(kept) != i+1 || sizes != i/35+1 {
				t.Fatal("missing tail or repeated size read")
			}
			if err := cl.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := owner.Close(); err != nil || owner.Failure() != nil {
		t.Fatal(err, owner.Failure())
	}
	for i, req := range kept {
		if !bytes.Equal(req.GetCheckTx().Tx, payload(i)) || app.seen[i].Load() != 1 ||
			i != 0 && !bytes.Equal(handles[i].Request.GetCheckTx().Tx, payload(i)) {
			t.Fatalf("scratch escaped through callback or request %d", i)
		}
	}
}

func TestDirectCheckWaitsForGroup(t *testing.T) {
	paused, release := make(chan struct{}, 2), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	app := &lifecycleApp{pause: func(id byte) {
		if id == 0 || id == 8 {
			paused <- struct{}{}
			<-release
		}
	}}
	_, cl := startChecks(t, app, func() int { return 33 })
	defer resume()
	var delivered atomic.Int32
	cl.SetResponseCallback(func(*abci.Request, *abci.Response) { delivered.Add(1) })
	recheck := func(i int) error {
		_, err := cl.CheckTxAsync(t.Context(), &abci.RequestCheckTx{Type: abci.CheckTxType_Recheck, Tx: []byte{byte(i)}})
		return err
	}
	for i := range 15 {
		if err := recheck(i); err != nil {
			t.Fatal(err)
		}
	}
	batch, direct := make(chan error, 1), make(chan error, 1)
	go func() { batch <- recheck(15) }()
	for range 2 {
		select {
		case <-paused:
		case <-time.After(3 * time.Second):
			t.Fatal("both checks did not reach the barrier")
		}
	}
	started := make(chan struct{})
	go func() {
		close(started)
		res, err := cl.CheckTx(t.Context(), &abci.RequestCheckTx{Tx: []byte{50}})
		if err == nil && (res == nil || res.Code != 0) {
			err = errors.New("direct check rejected")
		}
		direct <- err
	}()
	<-started
	select {
	case err := <-direct:
		t.Fatal("direct check passed the blocked workers", err)
	case <-time.After(50 * time.Millisecond):
	}
	if app.live.Load() != 2 || delivered.Load() != 0 {
		t.Fatal("early read or callback")
	}
	resume()
	for _, done := range []<-chan error{batch, direct} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("caller remained blocked")
		}
	}
	for i := 16; i < 33; i++ {
		if err := recheck(i); err != nil {
			t.Fatal(err)
		}
	}
	if err := cl.Flush(t.Context()); err != nil || delivered.Load() != 33 || app.live.Load() != 0 || app.calls.Load() != 34 {
		t.Fatal("unexpected callback or check count", err)
	}
}

func TestShutdownDuringDelivery(t *testing.T) {
	app := new(lifecycleApp)
	owner, cl := startChecks(t, app, func() int { return 35 })
	global, individual := 0, 0
	cl.SetResponseCallback(func(req *abci.Request, res *abci.Response) {
		if int(req.GetCheckTx().Tx[0]) != global || (res.GetCheckTx().Code == 0) != (global == 0) {
			t.Fatal("unexpected global response", global)
		}
		global++
		if global == 1 {
			owner.Shutdown()
		}
	})
	var handles []*abcicli.ReqRes
	for i := range 35 {
		rr, err := cl.CheckTxAsync(t.Context(), &abci.RequestCheckTx{Tx: []byte{byte(i)}, Type: abci.CheckTxType_Recheck})
		if err != nil {
			t.Fatal(err)
		}
		rr.SetCallback(func(r *abci.Response) {
			if individual != i || (r.GetCheckTx().Code == 0) != (i == 0) {
				t.Fatal("unexpected individual response", i)
			}
			individual++
		})
		handles = append(handles, rr)
	}
	if err := cl.Flush(t.Context()); err != nil || global != 35 || individual != 35 || app.calls.Load() != 16 || owner.Failure() != nil {
		t.Fatal("shutdown lost a callback or checked a later group", err)
	}
	joined := make(chan struct{})
	go func() {
		for _, rr := range handles {
			rr.Wait()
		}
		close(joined)
	}()
	select {
	case <-joined:
	case <-time.After(3 * time.Second):
		t.Fatal("pending handle after shutdown")
	}
}
