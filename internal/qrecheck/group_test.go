package qrecheck

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
)

type groupChecks struct {
	abci.BaseApplication
	singles atomic.Int32
	group   func(byte, []*abci.ResponseCheckTx) ([]*abci.ResponseCheckTx, error)
}

func groupResult(id byte) *abci.ResponseCheckTx {
	return &abci.ResponseCheckTx{Code: uint32(id % 3), GasWanted: int64(id) + 1}
}

func (a *groupChecks) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	a.singles.Add(1)
	return groupResult(req.Tx[0]), nil
}

func (a *groupChecks) RecheckGroup(txs [][]byte) ([]*abci.ResponseCheckTx, error) {
	if len(txs) < 1 || len(txs) > 8 {
		return nil, errors.New("unexpected half size")
	}
	first := txs[0][0]
	out := make([]*abci.ResponseCheckTx, len(txs))
	for i, tx := range txs {
		if tx[0] != first+byte(i) || cap(tx) != len(tx) {
			return nil, errors.New("unordered or unbounded snapshot")
		}
		out[i] = groupResult(tx[0])
	}
	return a.group(first, out)
}

func TestGroupCheckerDispatch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    int
		lengths map[int]int
		halves  map[byte]int
	}{
		{name: "serial", size: 32},
		{name: "singleton tail", size: 33, halves: map[byte]int{0: 8, 8: 8, 16: 8, 24: 8, 32: 1}},
		{name: "two singletons", size: 34, halves: map[byte]int{0: 8, 8: 8, 16: 8, 24: 8, 32: 1, 33: 1}},
		{name: "singleton and pair", size: 35, halves: map[byte]int{0: 8, 8: 8, 16: 8, 24: 8, 32: 1, 33: 2}},
		{name: "exact workspace then oversized", size: 33,
			lengths: map[int]int{0: 64 << 10, 1: 64 << 10, 2: 64 << 10, 3: 64 << 10, 4: 256<<10 + 1},
			halves:  map[byte]int{0: 2, 2: 2, 5: 8, 13: 8, 21: 6, 27: 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen [256]atomic.Bool
			app := &groupChecks{group: func(first byte, out []*abci.ResponseCheckTx) ([]*abci.ResponseCheckTx, error) {
				if tc.halves[first] != len(out) || seen[first].Swap(true) {
					return nil, errors.New("wrong or repeated half")
				}
				return out, nil
			}}
			owner, cl := startChecks(t, app, func() int { return tc.size })
			next := 0
			cl.SetResponseCallback(func(req *abci.Request, res *abci.Response) {
				got, want := res.GetCheckTx(), groupResult(byte(next))
				if int(req.GetCheckTx().Tx[0]) != next || got == nil || got.Code != want.Code || got.GasWanted != want.GasWanted {
					t.Errorf("wrong response for request %d", next)
				}
				next++
			})
			for i := range tc.size {
				tx := make([]byte, max(1, tc.lengths[i]))
				tx[0] = byte(i)
				if _, err := cl.CheckTxAsync(t.Context(), &abci.RequestCheckTx{Tx: tx, Type: abci.CheckTxType_Recheck}); err != nil {
					t.Fatal(err)
				}
				tx[0] ^= 0xff // Only the queued snapshot may reach a later group.
			}
			wantSingles := tc.size
			for first, width := range tc.halves {
				if !seen[first].Load() {
					t.Errorf("missing half starting at %d", first)
				}
				wantSingles -= width
			}
			if err := cl.Flush(t.Context()); err != nil || owner.Failure() != nil || next != tc.size || int(app.singles.Load()) != wantSingles {
				t.Fatalf("flush %v, failure %v, callbacks %d, single checks %d", err, owner.Failure(), next, app.singles.Load())
			}
		})
	}
}

func TestGroupCheckerSingletonFault(t *testing.T) {
	// The last three checks split 1 + 2. The first half must propagate
	// its read failure even though it needs no shared transaction.
	failure := errors.New("authenticated record read failed")
	app := &groupChecks{group: func(first byte, out []*abci.ResponseCheckTx) ([]*abci.ResponseCheckTx, error) {
		if first == 32 {
			return nil, failure
		}
		return out, nil
	}}
	owner, cl := startChecks(t, app, func() int { return 35 })
	var delivered int
	cl.SetResponseCallback(func(req *abci.Request, res *abci.Response) {
		result := res.GetCheckTx()
		if delivered >= 32 && (result == nil || result.Code == 0 || result.GasWanted != 0) {
			t.Errorf("published a failed tail response at %d", delivered)
		}
		delivered++
	})
	for i := range 35 {
		if _, err := cl.CheckTxAsync(t.Context(), &abci.RequestCheckTx{Tx: []byte{byte(i)}, Type: abci.CheckTxType_Recheck}); err != nil {
			t.Fatal(err)
		}
	}
	if err := cl.Flush(t.Context()); err != nil || !errors.Is(owner.Failure(), failure) || delivered != 35 {
		t.Fatal("lost tail, read fault or callback", err, owner.Failure(), delivered)
	}
}

func TestGroupCheckerJoinsBeforeDenying(t *testing.T) {
	early, late := errors.New("first pin failed"), errors.New("second pin failed")
	for _, tc := range []struct {
		name                string
		firstErr, secondErr error
		change              func([]*abci.ResponseCheckTx) []*abci.ResponseCheckTx
		wantPrefix          string
	}{
		{name: "short", change: func(r []*abci.ResponseCheckTx) []*abci.ResponseCheckTx { return r[:7] }, wantPrefix: "QNR2 check 8:"},
		{name: "extra", change: func(r []*abci.ResponseCheckTx) []*abci.ResponseCheckTx { return append(r, groupResult(16)) }, wantPrefix: "QNR2 check 8:"},
		{name: "missing item", wantPrefix: "QNR2 check 14:", change: func(r []*abci.ResponseCheckTx) []*abci.ResponseCheckTx {
			r[6] = nil
			return r
		}},
		{name: "storage", secondErr: late, wantPrefix: "QNR2 check 8:"},
		{name: "first error returns last", firstErr: early, secondErr: late, wantPrefix: "QNR2 check 0:"},
		{name: "shutdown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Hold the earlier half while the later one returns. No worker may publish a fault.
			started, returning, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			app := &groupChecks{group: func(first byte, out []*abci.ResponseCheckTx) ([]*abci.ResponseCheckTx, error) {
				if len(out) != 8 || first != 0 && first != 8 {
					return nil, errors.New("unexpected check after failure")
				}
				if first == 0 {
					close(started)
					<-release
					return out, tc.firstErr
				}
				select {
				case <-started:
				case <-release:
					return nil, errors.New("halves did not overlap")
				}
				defer close(returning)
				if tc.change != nil {
					out = tc.change(out)
				}
				if tc.secondErr != nil {
					return nil, tc.secondErr
				}
				return out, nil
			}}
			owner, cl := startChecks(t, app, func() int { return 33 })
			var delivered atomic.Int32
			cl.SetResponseCallback(func(req *abci.Request, res *abci.Response) {
				i := delivered.Add(1) - 1
				got := res.GetCheckTx()
				if int32(req.GetCheckTx().Tx[0]) != i || got == nil || got.Code == 0 || got.GasWanted != 0 {
					t.Errorf("expected FIFO denial at %d", i)
				}
			})
			done := make(chan error, 1)
			go func() {
				for i := range 33 {
					if _, err := cl.CheckTxAsync(t.Context(), &abci.RequestCheckTx{Tx: []byte{byte(i)}, Type: abci.CheckTxType_Recheck}); err != nil {
						done <- err
						return
					}
				}
				done <- cl.Flush(t.Context())
			}()
			select {
			case <-returning:
			case <-time.After(3 * time.Second):
				t.Fatal("second half did not run concurrently")
			}
			if owner.Failure() != nil || delivered.Load() != 0 {
				t.Fatal("published before both halves joined")
			}
			if tc.wantPrefix == "" {
				stopped := make(chan struct{})
				go func() {
					owner.Shutdown()
					close(stopped)
				}()
				select {
				case <-stopped:
				case <-time.After(3 * time.Second):
					t.Fatal("shutdown waited for an active half")
				}
			}
			resume()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("group did not drain")
			}
			got := owner.Failure()
			cause := tc.firstErr
			if cause == nil {
				cause = tc.secondErr
			}
			if tc.wantPrefix == "" {
				if got != nil {
					t.Fatal(got)
				}
			} else if got == nil || !strings.HasPrefix(got.Error(), tc.wantPrefix) || (cause != nil && !errors.Is(got, cause)) {
				t.Fatalf("wrong first failure: %v", got)
			}
			if delivered.Load() != 33 || app.singles.Load() != 0 || cl.Error() != nil {
				t.Fatal("lost callback, serial retry or transport error")
			}
		})
	}
}
