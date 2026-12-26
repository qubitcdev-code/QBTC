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
		started := make(chan struct{})
		var res *abci.ResponseCheckTx
		var readErr error
		workers.Go(func() {
			close(started)
			res, readErr = a.CheckTx(ctx, &abci.RequestCheckTx{Tx: req.Txs[0]})
		})
		<-started
		release()
		workers.Wait()
		var failure error
		if fail {
			failure = utxo.ErrCommitUncertain
		}
		if commitErr := <-committed; !errors.Is(commitErr, failure) || !errors.Is(readErr, failure) || res == nil || res.Code == 0 {
			t.Fatalf("inconsistent publication: commit=%v admission=%v err=%v", commitErr, res, readErr)
		}
		checkAdmission(t, a, next, !fail, failure)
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
