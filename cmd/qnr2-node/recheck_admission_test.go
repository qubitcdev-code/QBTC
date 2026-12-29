package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/mempool"
	rpctypes "github.com/cometbft/cometbft/rpc/jsonrpc/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

// Grant zero funds the committed transaction. Grants 1 through 35 can
// survive that commit and grant 36 remains available for a fresh admission.
const recheckSurvivors = 35

type recheckAdmissionHook struct {
	abci.Application
	check func(context.Context, abci.Application, *abci.RequestCheckTx) (*abci.ResponseCheckTx, error)
}

func (a recheckAdmissionHook) CheckTx(ctx context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	if req.Type == abci.CheckTxType_Recheck {
		return a.check(ctx, a.Application, req)
	}
	return a.Application.CheckTx(ctx, req)
}

type recheckGroupHook struct {
	abci.Application
	check func([][]byte) ([]*abci.ResponseCheckTx, error)
}

func (a recheckGroupHook) RecheckGroup(txs [][]byte) ([]*abci.ResponseCheckTx, error) {
	return a.check(txs)
}

func recheckBroadcast(t *testing.T, f *admissionFixture, tx types.Tx, valid bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", "/broadcast_tx_sync", nil)
	res, err := f.rpc.BroadcastTxSync(&rpctypes.Context{HTTPReq: req}, tx)
	want := uint32(1)
	if valid {
		want = 0
	}
	if err != nil || res == nil || !bytes.Equal(res.Hash, tx.Hash()) || res.Code != want {
		t.Fatalf("expected accepted=%v, got %v, %v", valid, res, err)
	}
}

func recheckTamper(tx types.Tx) types.Tx {
	damaged := types.Tx(bytes.Clone(tx))
	damaged[len(damaged)-mldsa65.SignatureSize] ^= 1
	return damaged
}

func TestRecheckAdmissionFreshValidation(t *testing.T) {
	for _, compact := range []bool{false, true} {
		t.Run(fmt.Sprintf("compact=%v", compact), func(t *testing.T) {
			// The committed transaction is in the middle of the original
			// queue. Its competing spend and a changed signature must each
			// be rejected without affecting their valid neighbors.
			const altered = 16
			positions := make(map[string]int, recheckSurvivors)
			var seen [recheckSurvivors]atomic.Int32
			var groups atomic.Int32
			wrap := func(app abci.Application) abci.Application {
				return recheckGroupHook{app, func(txs [][]byte) ([]*abci.ResponseCheckTx, error) {
					groups.Add(1)
					private := slices.Clone(txs)
					for j, tx := range txs {
						i, ok := positions[string(tx)]
						if !ok {
							t.Error("rechecked a committed or unknown transaction")
							continue
						}
						seen[i].Add(1)
						if i == altered {
							// Change only the private input to the real ledger.
							private[j] = recheckTamper(tx)
						}
					}
					return app.(admissionLedger).RecheckGroup(private)
				}}
			}
			f, clients := newRecheckFixture(t, compact, recheckSurvivors+2, wrap)
			var queue, want types.Txs
			for i := range recheckSurvivors {
				if i == 10 {
					recheckBroadcast(t, f, f.request.Txs[0], true)
				}
				fee := uint64(8)
				if i == 0 {
					fee = 16
				}
				tx := f.spend(uint32(i), fee)
				if i == altered {
					recheckBroadcast(t, f, recheckTamper(tx), false)
				}
				recheckBroadcast(t, f, tx, true)
				positions[string(tx)] = i
				queue = append(queue, tx)
				if i != 0 && i != altered {
					want = append(want, tx)
				}
			}
			if len(positions) != recheckSurvivors || f.pool.Size() != recheckSurvivors+1 {
				t.Fatal("incomplete signed queue")
			}
			f.commitAndRecheck(t, nil)
			// Two full pairs of eight, then a singleton and a pair.
			if got := groups.Load(); got != 6 {
				t.Fatalf("expected six grouped reads, got %d", got)
			}
			for i := range seen {
				if got := seen[i].Load(); got != 1 {
					t.Fatalf("transaction %d checked %d times", i, got)
				}
			}
			var size int64
			for _, tx := range want {
				size += int64(len(tx))
			}
			got := f.pool.ReapMaxTxs(-1)
			if !slices.EqualFunc(got, want, func(a, b types.Tx) bool { return bytes.Equal(a, b) }) ||
				f.pool.Size() != len(want) || f.pool.SizeBytes() != size {
				t.Fatal("wrong FIFO survivors or byte accounting")
			}
			recheckBroadcast(t, f, queue[0], false)
			recheckBroadcast(t, f, queue[altered], true)
			if f.pool.Size() != len(want)+1 || clients.Failure() != nil || f.app.Failure() != nil {
				t.Fatal("an ordinary rejection poisoned the next admission")
			}
		})
	}
}

func TestRecheckAdmissionBeforePublication(t *testing.T) {
	for _, compact := range []bool{false, true} {
		for _, fault := range []string{"close", "halt", "checksum"} {
			for _, grouped := range []bool{false, true} {
				t.Run(fmt.Sprintf("compact=%v/grouped=%v/%s", compact, grouped, fault), func(t *testing.T) {
					testRecheckAdmissionBeforePublication(t, compact, grouped, fault)
				})
			}
		}
	}
}

func testRecheckAdmissionBeforePublication(t *testing.T, compact, grouped bool, fault string) {
	t.Helper()
	const group = 16
	ctx := t.Context()
	var f *admissionFixture
	conflict := func() error {
		request := *f.request
		request.Hash = bytes.Repeat([]byte{2}, 32)
		_, err := f.consensus.FinalizeBlock(ctx, &request)
		if !errors.Is(err, utxo.ErrConflictingBlock) {
			return fmt.Errorf("conflict failed to halt the ledger: %v", err)
		}
		return nil
	}
	var valid, active, halves atomic.Int32
	injected := fmt.Errorf("injected recheck read: %w", bolt.ErrChecksum)
	after := func(count int32) error {
		if valid.Add(count) != group {
			return nil
		}
		// Hold the final successful response until termination is visible.
		if fault == "checksum" {
			return injected
		}
		done := make(chan error, 1)
		go func() {
			if fault == "close" {
				done <- f.app.Close()
			} else {
				done <- conflict()
			}
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("termination blocked behind the recheck group")
		}
		return nil
	}
	wrap := func(app abci.Application) abci.Application {
		if grouped {
			return recheckGroupHook{app, func(txs [][]byte) ([]*abci.ResponseCheckTx, error) {
				active.Add(1)
				defer active.Add(-1)
				halves.Add(1)
				res, err := app.(admissionLedger).RecheckGroup(txs)
				if err != nil || len(txs) != 8 || len(res) != len(txs) {
					return res, err
				}
				for _, result := range res {
					if result == nil || result.Code != 0 {
						return res, nil
					}
				}
				return res, after(8)
			}}
		}
		return recheckAdmissionHook{app, func(ctx context.Context, next abci.Application, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
			active.Add(1)
			defer active.Add(-1)
			res, err := next.CheckTx(ctx, req)
			if err != nil || res == nil || res.Code != 0 {
				return res, err
			}
			return res, after(1)
		}}
	}
	f, clients := newRecheckFixture(t, compact, recheckSurvivors+2, wrap)
	recheckBroadcast(t, f, f.request.Txs[0], true)
	for i := uint32(1); i <= recheckSurvivors; i++ {
		recheckBroadcast(t, f, f.spend(i, 8), true)
	}
	fresh := f.spend(recheckSurvivors+1, 8)
	if f.pool.Size() != recheckSurvivors+1 {
		t.Fatal("missing admitted transactions")
	}
	f.commitAndRecheck(t, func() {
		check, err := f.app.CheckTx(ctx, &abci.RequestCheckTx{Tx: fresh})
		if err != nil || check == nil || check.Code != 0 {
			t.Fatal("late broadcast was already invalid before the fault", err)
		}
	})
	if grouped && halves.Load() != 2 {
		t.Fatalf("expected both grouped reads, got %d", halves.Load())
	}
	if valid.Load() != group || active.Load() != 0 || f.pool.Size() != 0 || f.pool.SizeBytes() != 0 {
		t.Fatalf("unpublished work survived %s: valid=%d active=%d queued=%d bytes=%d",
			fault, valid.Load(), active.Load(), f.pool.Size(), f.pool.SizeBytes())
	}
	first := clients.Failure()
	select {
	case <-clients.Failed():
		if fault != "checksum" || !errors.Is(first, injected) || !errors.Is(first, bolt.ErrChecksum) {
			t.Fatalf("wrong client failure for %s: %v", fault, first)
		}
	default:
		if fault == "checksum" || first != nil {
			t.Fatalf("wrong failure notification for %s: %v", fault, first)
		}
	}
	var ledgerErr error
	switch fault {
	case "halt":
		ledgerErr = utxo.ErrConflictingBlock
	case "close":
		ledgerErr = bolt.ErrDatabaseNotOpen
	}
	check, err := f.app.CheckTx(ctx, &abci.RequestCheckTx{Tx: fresh})
	if !errors.Is(err, ledgerErr) || check == nil || (check.Code == 0) != (fault == "checksum") {
		t.Fatalf("unexpected direct ledger result after %s: %v, %v", fault, check, err)
	}
	var haltErr error
	if fault == "halt" {
		haltErr = utxo.ErrConflictingBlock
	}
	if !errors.Is(f.app.Failure(), haltErr) || f.app.Closed() != (fault == "close") {
		t.Fatalf("wrong application status after %s: closed=%v failure=%v", fault, f.app.Closed(), f.app.Failure())
	}
	// Exercise the actual synchronous RPC and the CList callback contract.
	// Both must reject even when the underlying ledger is still healthy.
	recheckBroadcast(t, f, fresh, false)
	var responses []uint32
	err = f.pool.CheckTx(fresh, func(r *abci.ResponseCheckTx) {
		responses = append(responses, r.Code)
	}, mempool.TxInfo{})
	if err != nil || !slices.Equal(responses, []uint32{1}) || f.pool.Size() != 0 || f.pool.SizeBytes() != 0 {
		t.Fatalf("late admission after %s: %v, %v", fault, responses, err)
	}
	if fault == "checksum" {
		if err := conflict(); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(f.app.Failure(), utxo.ErrConflictingBlock) || clients.Failure() != first {
			t.Fatal("a subsequent application halt replaced the first client failure")
		}
	} else if clients.Failure() != nil {
		t.Fatal("expected shutdown became an independent client fault")
	}
}

type closingError struct{ err error }

func (c closingError) Close() error { return c.err }

func TestNodeCloseErrors(t *testing.T) {
	for _, first := range []error{nil, utxo.ErrConflictingBlock} {
		result := first
		closeNodeResource(&result, closingError{nil})
		if result != first {
			t.Fatal("clean close changed the result")
		}
		closeNodeResource(&result, closingError{bolt.ErrChecksum})
		if !errors.Is(result, bolt.ErrChecksum) || first != nil && !errors.Is(result, first) {
			t.Fatal("lost an application or close error", result)
		}
	}
}

type pauseDirect struct {
	abci.Application
	entered, release chan struct{}
	fault            string
}

func (a pauseDirect) CheckTx(ctx context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	res, err := a.Application.CheckTx(ctx, req)
	if err != nil || res == nil || res.Code != 0 {
		return res, err
	}
	close(a.entered)
	<-a.release
	switch a.fault {
	case "read":
		return nil, bolt.ErrChecksum
	case "empty":
		return nil, nil
	}
	return res, nil
}

func TestDirectCheckBeforePublication(t *testing.T) {
	for _, fault := range []string{"shutdown", "close", "halt", "read", "empty"} {
		t.Run(fault, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			f, clients := newRecheckFixture(t, false, 2, func(app abci.Application) abci.Application {
				return pauseDirect{app, entered, release, fault}
			})
			f.commitAndRecheck(t, nil)
			tx := f.spend(1, 8)
			reply := make(chan error, 1)
			go func() {
				res, err := f.rpc.CheckTx(&rpctypes.Context{}, tx)
				if fault == "read" || fault == "empty" {
					if res != nil || err == nil || !errors.Is(clients.Failure(), err) || fault == "read" && !errors.Is(err, bolt.ErrChecksum) {
						reply <- fmt.Errorf("missing RPC or host fault: %v, %v", err, clients.Failure())
						return
					}
				} else if err != nil || res == nil || res.Code != 1 || clients.Failure() != nil {
					reply <- fmt.Errorf("invalid shutdown reply: %v, %v", res, err)
					return
				}
				reply <- nil
			}()
			select {
			case <-entered:
			case err := <-reply:
				t.Fatal("check failed before publication", err)
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("direct check blocked")
			}
			switch fault {
			case "shutdown":
				clients.Shutdown()
			case "close":
				if err := f.app.Close(); err != nil {
					t.Error(err)
				}
			case "halt":
				conflict := *f.request
				conflict.Hash = bytes.Repeat([]byte{7}, 32)
				if _, err := f.consensus.FinalizeBlock(t.Context(), &conflict); !errors.Is(err, utxo.ErrConflictingBlock) {
					t.Error("ledger did not halt", err)
				}
			}
			close(release)
			select {
			case err := <-reply:
				if err != nil || f.pool.Size() != 0 {
					t.Fatal("direct check altered the pool or failed", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("direct check did not return")
			}
		})
	}
}
