package qrecheck

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	abcicli "github.com/cometbft/cometbft/abci/client"
	abci "github.com/cometbft/cometbft/abci/types"
)

type faultScript struct {
	abci.BaseApplication
	faults map[int]error // A present nil error injects a missing response.
	seen   [256]atomic.Int32
}

func (a *faultScript) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	id := req.Tx[0]
	a.seen[id].Add(1)
	if err, inject := a.faults[int(id)]; inject {
		return nil, err
	}
	return &abci.ResponseCheckTx{}, nil
}

func TestRecheckTerminalErrors(t *testing.T) {
	first := errors.New("injected read failure")
	second := errors.New("independent read failure")
	const budget = 256 << 10
	for _, tc := range []struct {
		name       string
		size, sent int
		broadcast  bool
		direct     bool // Inject a synchronous RPC error before failAfter.
		lengths    map[int]int
		faults     map[int]error
		accepted   int // Already published successes, never rolled back.
		checked    int // Prefix actually passed to the application.
		failAfter  int // Number of submissions at failure, or zero for Flush.
	}{
		{
			name: "byte limit before enqueue", size: 33, sent: 33,
			lengths: map[int]int{0: budget / 2, 1: budget/2 - 1, 2: 2},
			faults:  map[int]error{1: first}, checked: 2, failAfter: 3,
		},
		{
			name: "oversize triggers earlier failure", size: 33, sent: 33,
			lengths: map[int]int{1: budget + 1},
			faults:  map[int]error{0: first}, checked: 1, failAfter: 2,
		},
		{
			name: "oversize fails after earlier successes", size: 33, sent: 33,
			lengths: map[int]int{2: budget + 1},
			faults:  map[int]error{2: first}, accepted: 2, checked: 3, failAfter: 3,
		},
		{
			name: "independent errors in both halves", size: 33, sent: 33,
			faults: map[int]error{7: first, 15: second}, checked: 16, failAfter: 16,
		},
		{
			name: "second half error", size: 33, sent: 33,
			faults: map[int]error{15: first}, checked: 16, failAfter: 16,
		},
		{
			name: "first half empty response", size: 33, sent: 33,
			faults: map[int]error{7: nil}, checked: 16, failAfter: 16,
		},
		{
			name: "second half empty response", size: 33, sent: 33,
			faults: map[int]error{15: nil}, checked: 16, failAfter: 16,
		},
		{
			name: "second group", size: 33, sent: 33,
			faults: map[int]error{23: first}, accepted: 16, checked: 32, failAfter: 32,
		},
		{
			name: "last request drains short tail", size: 33, sent: 33,
			faults: map[int]error{32: first}, accepted: 32, checked: 33, failAfter: 33,
		},
		{
			name: "short serial pass", size: 32, sent: 32,
			faults: map[int]error{1: first}, accepted: 1, checked: 2, failAfter: 2,
		},
		{
			name: "synchronous broadcast", broadcast: true, sent: 3,
			faults: map[int]error{1: first}, accepted: 1, checked: 2, failAfter: 2,
		},
		{
			name: "direct check during partial group", direct: true, size: 35, sent: 35,
			faults: map[int]error{254: first}, accepted: 16, checked: 16, failAfter: 20,
		},
		{
			name: "bound empty queue", size: 0, sent: 2, failAfter: 1,
		},
		{
			name: "short size too small", size: 3, sent: 4, accepted: 3, checked: 3, failAfter: 4,
		},
		{
			name: "size too small", size: 33, sent: 34, accepted: 33, checked: 33, failAfter: 34,
		},
		{
			name: "size too large after full groups", size: 34, sent: 32, accepted: 32, checked: 32,
		},
		{
			name: "flush with unpublished tail", size: 35, sent: 33, accepted: 32, checked: 32,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &faultScript{faults: tc.faults}
			clients := New(app, func() bool { return false })
			clients.Bind(func() int { return tc.size })
			failed := clients.Failed()
			t.Cleanup(func() {
				if err := clients.Close(); err != nil {
					t.Error(err)
				}
			})
			client, err := clients.NewABCIClient()
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Start(); err != nil {
				t.Fatal(err)
			}

			var original error
			checkFailure := func(want bool) {
				t.Helper()
				var signaled bool
				select {
				case <-failed:
					signaled = true
				default:
				}
				got := clients.Failure()
				if signaled != want || (got != nil) != want || clients.Failed() != failed {
					t.Fatalf("failure signal = %t, error = %v, want failure = %t", signaled, got, want)
				}
				if err := client.Error(); err != nil {
					t.Fatalf("failure escaped as a CometBFT client error: %v", err)
				}
				if want && original == nil {
					original = got
				}
				if want && !errors.Is(got, original) {
					t.Fatalf("first error changed from %v to %v", original, got)
				}
			}
			checkFailure(false)

			type event struct {
				id     int
				denied bool
			}
			result := func(id int, res *abci.Response) event {
				t.Helper()
				if res == nil || res.GetCheckTx() == nil {
					t.Fatalf("missing result for request %d", id)
				}
				return event{id, res.GetCheckTx().Code != 0}
			}
			var global, individual []event
			var handles []*abcicli.ReqRes
			client.SetResponseCallback(func(req *abci.Request, res *abci.Response) {
				global = append(global, result(int(req.GetCheckTx().Tx[0]), res))
			})
			submit := func(id int, kind abci.CheckTxType) {
				t.Helper()
				tx := make([]byte, max(1, tc.lengths[id]))
				tx[0] = byte(id)
				rr, err := client.CheckTxAsync(t.Context(), &abci.RequestCheckTx{Tx: tx, Type: kind})
				if err != nil || rr == nil {
					t.Fatalf("request %d: missing handle or unexpected transport error: %v", id, err)
				}
				handles = append(handles, rr)
				rr.SetCallback(func(res *abci.Response) {
					individual = append(individual, result(id, res))
				})
			}
			checkCount := func(want int) {
				t.Helper()
				if len(global) != want || len(individual) != want {
					t.Fatalf("global callbacks = %d, handle callbacks = %d, want %d each", len(global), len(individual), want)
				}
			}
			kind := abci.CheckTxType_Recheck
			if tc.broadcast {
				kind = abci.CheckTxType_New
			}
			for i := range tc.sent {
				if tc.direct && i+1 == tc.failAfter {
					checkCount(tc.accepted)
					res, err := client.CheckTx(t.Context(), &abci.RequestCheckTx{Tx: []byte{254}})
					if res != nil || !errors.Is(err, first) || app.seen[254].Load() != 1 {
						t.Fatalf("direct check during recheck: response %v, error %v", res, err)
					}
					checkFailure(true)
					if !errors.Is(original, first) {
						t.Fatal("lost the direct check failure")
					}
					// Only the CList caller publishes pending rechecks.
					checkCount(tc.accepted)
				}
				submit(i, kind)
				broken := tc.failAfter > 0 && i+1 >= tc.failAfter
				checkFailure(broken)
				if broken || tc.broadcast || tc.size <= 32 {
					checkCount(i + 1)
				}
			}
			// Only an incorrect advertised count can leave work for Flush.
			if tc.failAfter == 0 {
				checkCount(tc.accepted)
			} else {
				checkCount(tc.sent)
			}
			if err := client.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			checkFailure(true)
			checkCount(tc.sent)
			submit(tc.sent, abci.CheckTxType_New)
			submit(tc.sent+1, abci.CheckTxType_Recheck)
			checkCount(tc.sent + 2)
			if err := client.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			res, err := client.CheckTx(t.Context(), &abci.RequestCheckTx{Tx: []byte{255}})
			if err != nil || res == nil || res.Code == 0 || app.seen[255].Load() != 0 {
				t.Fatalf("direct check after failure: response %v, error %v", res, err)
			}
			checkFailure(true)

			// A callback alone does not release a caller waiting on ReqRes.
			done := make(chan struct{})
			go func() {
				defer close(done)
				for _, rr := range handles {
					rr.Wait()
				}
			}()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("a returned request handle was never completed")
			}
			if err := clients.Close(); err != nil {
				t.Fatal(err)
			}
			checkFailure(true)
			checkCount(len(handles))
			for i, rr := range handles {
				want := event{i, i >= tc.accepted}
				got := result(int(rr.Request.GetCheckTx().Tx[0]), rr.Response)
				if got != want || global[i] != want || individual[i] != want {
					t.Fatalf("request %d: handle %v, global %v, callback %v, want %v", i, got, global[i], individual[i], want)
				}
				calls := app.seen[i].Load()
				if (i < tc.checked && calls != 1) || (i >= tc.checked && calls != 0) {
					t.Fatalf("request %d reached CheckTx %d times, expected checked prefix of %d", i, calls, tc.checked)
				}
				if tc.faults[i] == first && !errors.Is(original, first) {
					t.Fatalf("first application error lost: %v", original)
				}
			}
		})
	}
}
