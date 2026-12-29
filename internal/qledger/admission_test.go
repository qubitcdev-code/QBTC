package qledger

import (
	"bytes"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func admissionSpend(t *testing.T, resident bool) (*Application, *abci.RequestFinalizeBlock, []byte) {
	t.Helper()
	path := t.TempDir() + "/admission.db"
	if resident {
		appMust(t, packedFixture(t, path, true).Close())
	}
	return admissionPayment(t, path)
}

func admissionPayment(t *testing.T, path string) (*Application, *abci.RequestFinalizeBlock, []byte) {
	t.Helper()
	a := testApplication(t, path)
	s, _ := a.Store().Tip()
	p := utxo.Outpoint{TxID: digest("grant", s.network[:], make([]byte, 4))}
	c, err := a.Store().Lookup(p)
	appMust(t, err)
	first, next := signLedger(t, s, p, c, 8)
	c.Value, err = c.Value.Sub(utxo.AmountFromUint64(8))
	appMust(t, err)
	second, _ := signLedger(t, s, next, c, 4)
	checkAdmission(t, a, first, false, nil)
	_, init := appProfile(t)
	_, err = a.InitChain(t.Context(), init)
	appMust(t, err)
	return a, appRequest(a, ledgerBlock(s, init.Time, first)), second
}

func checkAdmission(t *testing.T, a *Application, raw []byte, accept bool, failure error) {
	t.Helper()
	for _, kind := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
		res, err := a.CheckTx(t.Context(), &abci.RequestCheckTx{Tx: raw, Type: kind})
		if !errors.Is(err, failure) || res == nil || (res.Code == 0) != accept {
			t.Fatalf("admission %v: want accepted=%v err=%v, got %v %v", kind, accept, failure, res, err)
		}
	}
}

func TestAdmissionPublishedOnly(t *testing.T) {
	for _, resident := range []bool{false, true} {
		a, req, next := admissionSpend(t, resident)
		first := req.Txs[0]
		bad := bytes.Clone(first)
		bad[len(first)-mldsa65.SignatureSize] ^= 1
		checkAdmission(t, a, first, true, nil)
		checkAdmission(t, a, bad, false, nil)
		_, err := a.FinalizeBlock(t.Context(), req)
		appMust(t, err)
		checkAdmission(t, a, first, true, nil)
		checkAdmission(t, a, next, false, nil)
		_, err = a.Commit(t.Context(), nil)
		appMust(t, err)
		checkAdmission(t, a, first, false, nil)
		checkAdmission(t, a, next, true, nil)
		appMust(t, a.store.db.Update(func(tx *bolt.Tx) error {
			j, err := journalFor(tx)
			if err != nil {
				return err
			}
			key, row := j.Cursor().Last()
			edited := bytes.Clone(row)
			edited[len(edited)-1] ^= 1
			return j.Put(bytes.Clone(key), edited)
		}))
		checkAdmission(t, a, next, false, errStore)
		appMust(t, a.Close())
		checkAdmission(t, a, next, false, bolt.ErrDatabaseNotOpen)
	}
}

func TestAdmissionBeforeInit(t *testing.T) {
	for _, halt := range []bool{false, true} {
		app := testApplication(t, t.TempDir()+"/before-init.db")
		checkAdmission(t, app, nil, false, nil)
		want := bolt.ErrDatabaseNotOpen
		if halt {
			want = utxo.ErrUninitialized
			if _, err := app.FinalizeBlock(t.Context(), nil); !errors.Is(err, want) {
				t.Fatal("missing failure before initialization", err)
			}
			checkAdmission(t, app, nil, false, want)
		}
		appMust(t, app.Close())
		checkAdmission(t, app, nil, false, want)
	}
}

func TestCommitAfterClose(t *testing.T) {
	for name, provision := range map[string]func(*testing.T, string) *Store{
		"disk": nil, "resident": residentFixture, "height": heightFixture,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			path := t.TempDir() + "/lifecycle.db"
			if provision != nil {
				appMust(t, provision(t, path).Close())
			}
			a, req, child := admissionPayment(t, path)
			parent := req.Txs[0]
			initial, genesis := a.Store().Tip()
			preview, err := a.FinalizeBlock(ctx, req)
			appMust(t, err)
			reopen := func() {
				t.Helper()
				appMust(t, a.Close())
				if res, err := a.Commit(ctx, nil); res != nil || !errors.Is(err, bolt.ErrDatabaseNotOpen) || a.Failure() != nil {
					t.Fatalf("commit after close: response=%v err=%v failure=%v", res, err, a.Failure())
				}
				select {
				case <-a.Failed():
					t.Fatal("ordinary close signaled a fatal error")
				default:
				}
				appMust(t, a.Close())
				a = testApplication(t, path)
			}
			reopen()
			if s, root := a.Store().Tip(); s.Height() != 0 || root != genesis {
				t.Fatal("close published the pending payment")
			}
			checkAdmission(t, a, parent, true, nil)
			checkAdmission(t, a, child, false, nil)

			// Retry the same signed parent, then spend its output after
			// recovery. The first fee burns in full and the second rounds
			// down to zero per validator.
			for _, want := range []struct {
				height int64
				burned uint64
			}{{1, 8}, {2, 12}} {
				if want.height == 2 {
					s, _ := a.Store().Tip()
					req = appRequest(a, ledgerBlock(s, s.at.Add(time.Second), child))
				}
				final, err := a.FinalizeBlock(ctx, req)
				appMust(t, err)
				if want.height == 1 && !bytes.Equal(final.AppHash, preview.AppHash) {
					t.Fatal("resubmission changed the predicted root")
				}
				if res, err := a.Commit(ctx, nil); err != nil || res == nil || a.pending != nil {
					t.Fatal("open commit failed to publish the preview", err)
				}
				root, chain, err := a.Store().JournalCheckpoint(want.height)
				appMust(t, err)
				if s, tip := a.Store().Tip(); s.Height() != want.height || tip != root || !bytes.Equal(root[:], final.AppHash) {
					t.Fatal("first commit did not publish the expected root")
				}
				// Retry only the first height. Close immediately after the
				// single successful commit of the child.
				if want.height == 1 {
					if res, err := a.Commit(ctx, nil); err != nil || res == nil {
						t.Fatal("duplicate commit failed", err)
					}
					again, digest, err := a.Store().JournalCheckpoint(want.height)
					appMust(t, err)
					if again != root || digest != chain {
						t.Fatal("duplicate commit changed history")
					}
				}
				reopen()
				s, tip := a.Store().Tip()
				got, digest, err := a.Store().JournalCheckpoint(want.height)
				appMust(t, err)
				burn := utxo.AmountFromUint64(want.burned)
				live, err := initial.Live().Sub(burn)
				appMust(t, err)
				if s.Height() != want.height || tip != root || got != root || chain != digest || !bytes.Equal(root[:], final.AppHash) ||
					s.Totals().Burned != burn || s.Live() != live || s.Counters().Fees != ([4]utxo.Amount{}) {
					t.Fatal("recovery changed history or payment accounting", want.height)
				}
				_, err = a.CheckDecision(req)
				appMust(t, err)
				checkAdmission(t, a, parent, false, nil)
				checkAdmission(t, a, child, want.height == 1, nil)
			}
		})
	}
}

func TestCommitCloseOrder(t *testing.T) {
	for _, first := range []string{"commit", "close"} {
		t.Run(first, func(t *testing.T) {
			ctx := t.Context()
			path := t.TempDir() + "/order.db"
			appMust(t, heightFixture(t, path).Close())
			a, req, child := admissionPayment(t, path)
			_, genesis := a.Store().Tip()
			preview, err := a.FinalizeBlock(ctx, req)
			appMust(t, err)

			// Keep the first operation inside the application lock while
			// it waits for the store. Exercise each operation going first.
			var workers sync.WaitGroup
			var res *abci.ResponseCommit
			var commitErr, closeErr error
			commit := func() { res, commitErr = a.Commit(ctx, nil) }
			shutdown := func() { closeErr = a.Close() }
			lead, follow := commit, shutdown
			if first == "close" {
				lead, follow = shutdown, commit
			}
			a.store.mu.RLock()
			release := sync.OnceFunc(a.store.mu.RUnlock)
			defer workers.Wait()
			defer release()
			workers.Go(lead)
			deadline := time.Now().Add(5 * time.Second)
			for a.mu.TryLock() {
				a.mu.Unlock()
				if time.Now().After(deadline) {
					t.Fatal("first operation did not acquire the application lock")
				}
				runtime.Gosched()
			}
			started := make(chan struct{})
			workers.Go(func() {
				close(started)
				follow()
			})
			<-started
			release()
			workers.Wait()
			appMust(t, closeErr)
			b := testApplication(t, path)
			s, root := b.Store().Tip()
			if first == "commit" {
				if res == nil || commitErr != nil || s.Height() != 1 || !bytes.Equal(root[:], preview.AppHash) {
					t.Fatal("acknowledged commit did not survive close", commitErr)
				}
			} else if res != nil || !errors.Is(commitErr, bolt.ErrDatabaseNotOpen) || s.Height() != 0 || root != genesis {
				t.Fatal("close did not discard the preview", commitErr)
			}
			checkAdmission(t, b, req.Txs[0], first == "close", nil)
			checkAdmission(t, b, child, first == "commit", nil)
		})
	}
}

func TestAdmissionWaitsForCommit(t *testing.T) {
	for _, fail := range []bool{false, true} {
		a, req, next := admissionSpend(t, true)
		ctx := t.Context()
		_, err := a.FinalizeBlock(ctx, req)
		appMust(t, err)
		if fail {
			a.pending.next.root[0] ^= 1
		}
		// Hold the database writer until Commit owns the store lock.
		blocker, err := a.store.db.Begin(true)
		appMust(t, err)
		var workers sync.WaitGroup
		defer workers.Wait()
		release := sync.OnceFunc(func() { appMust(t, blocker.Rollback()) })
		defer release()
		committed := make(chan error, 1)
		workers.Go(func() {
			_, err := a.Commit(ctx, nil)
			committed <- err
		})
		deadline := time.Now().Add(5 * time.Second)
		for a.store.mu.TryRLock() {
			a.store.mu.RUnlock()
			if time.Now().After(deadline) {
				t.Fatal("commit did not take the exclusive store lock")
			}
			runtime.Gosched()
		}
		started := make(chan struct{}, 2)
		var res *abci.ResponseCheckTx
		var results []*abci.ResponseCheckTx
		var readErr, groupErr error
		workers.Go(func() {
			started <- struct{}{}
			res, readErr = a.CheckTx(ctx, &abci.RequestCheckTx{Tx: req.Txs[0]})
		})
		workers.Go(func() {
			started <- struct{}{}
			results, groupErr = a.RecheckGroup([][]byte{req.Txs[0], next})
		})
		<-started
		<-started
		release()
		workers.Wait()
		var failure error
		if fail {
			failure = utxo.ErrCommitUncertain
		}
		commitErr := <-committed
		if !errors.Is(commitErr, failure) || !errors.Is(readErr, failure) || res == nil || res.Code == 0 {
			t.Fatalf("inconsistent publication: commit=%v admission=%v err=%v", commitErr, res, readErr)
		}
		if fail {
			if groupErr != commitErr || results != nil {
				t.Fatal("group did not observe the original commit failure", groupErr, results)
			}
		} else if groupErr != nil || len(results) != 2 || results[0] == nil || results[1] == nil ||
			results[0].Code != 1 || results[1].Code != 0 {
			t.Fatal("group did not observe the new checkpoint", groupErr, results)
		}
		checkAdmission(t, a, next, !fail, failure)
		if fail {
			appMust(t, a.Close())
			if res, err := a.Commit(ctx, nil); res != nil || err != commitErr || a.Failure() != commitErr {
				t.Fatal("close masked the original commit failure", err)
			}
		}
	}
}

func TestAdmissionHaltDuringRead(t *testing.T) {
	a, req, _ := admissionSpend(t, true)
	ctx := t.Context()
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var workers sync.WaitGroup
	defer workers.Wait()
	defer resume()
	read := make(chan error, 1)
	workers.Go(func() {
		read <- a.committedView(func(tx *bolt.Tx, s State) error {
			trial := selection(s)
			if !trial.accept(tx, req.Txs[0]) {
				return errInvalid
			}
			close(entered)
			<-release
			return nil
		})
	})
	select {
	case <-entered:
	case err := <-read:
		t.Fatal("could not hold the admission read", err)
	}
	halted := make(chan error, 1)
	workers.Go(func() {
		_, err := a.FinalizeBlock(ctx, req)
		if err == nil {
			req.Hash[0] ^= 1
			_, err = a.FinalizeBlock(ctx, req)
		}
		halted <- err
	})
	select {
	case err := <-halted:
		if !errors.Is(err, utxo.ErrConflictingBlock) {
			t.Fatal("unexpected finalization error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("finalization blocked behind admission")
	}
	resume()
	if err := <-read; !errors.Is(err, utxo.ErrConflictingBlock) {
		t.Fatal("read ignored halt during validation", err)
	}
	checkAdmission(t, a, req.Txs[0], false, utxo.ErrConflictingBlock)
}
