package qindex

import (
	"bytes"
	"context"
	"runtime"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

func indexCall(f func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f() }()
	return done
}

func awaitIndexCall(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		indexOK(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("index call did not finish")
	}
}

func legacyView(t *testing.T, dir string) dbm.DB {
	t.Helper()
	view, err := dbm.NewGoLevelDBWithOpts("tx_index", dir, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	indexOK(t, err)
	t.Cleanup(func() { indexOK(t, view.Close()) })
	return view
}

type tableGate struct {
	ctx    context.Context
	resume chan struct{}
}

// Pause each table write independently. Cancellation must always release
// a waiter, even on an early test failure.
func gatedIndex(t *testing.T, ctx context.Context, dir string, opts opt.Options) (dbm.DB, <-chan tableGate) {
	t.Helper()
	armed := make(chan struct{})
	gates := make(chan tableGate)
	wait := paceWait(func(ctx context.Context, _ int) error {
		select {
		case <-armed:
		default:
			t.Error("journal recovery used the table budget")
			return nil
		}
		gate := tableGate{ctx, make(chan struct{})}
		select {
		case gates <- gate:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-gate.resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	db, err := openWithBudget(ctx, dir, opts, wait)
	indexOK(t, err)
	t.Cleanup(func() { indexOK(t, db.Close()) })
	close(armed)
	return db, gates
}

func awaitTable(t *testing.T, gates <-chan tableGate, done <-chan error) tableGate {
	t.Helper()
	select {
	case gate := <-gates:
		return gate
	case err := <-done:
		t.Fatalf("call bypassed the table budget: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("call did not enter the table budget")
	}
	return tableGate{}
}

func TestTableStorageReleaseDuringLevelCompaction(t *testing.T) {
	for _, mode := range []string{"cancel", "close"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			kept, key, other := []byte("b"), []byte("k"), []byte("z")
			// Keep one key in L1 and replace the other in the WAL.
			func() {
				legacy, err := dbm.NewGoLevelDB("tx_index", dir)
				indexOK(t, err)
				defer func() { indexOK(t, legacy.Close()) }()
				indexOK(t, legacy.SetSync(kept, []byte("original")))
				indexOK(t, legacy.SetSync(key, []byte("old")))
				indexOK(t, legacy.Compact(nil, nil))
				indexOK(t, legacy.SetSync(key, []byte("recovered")))
			}()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			db, gates := gatedIndex(t, ctx, dir, opt.Options{ErrorIfMissing: true})
			checkLevels := func(l0 int) {
				t.Helper()
				var s leveldb.DBStats
				indexOK(t, db.(*database).db.Stats(&s))
				if n := s.LevelTablesCounts; len(n) != 2 || n[0] != l0 || n[1] != 1 || s.MemComp != 0 {
					t.Fatalf("unexpected tables %v or memory flushes %d", n, s.MemComp)
				}
			}
			checkLevels(1)

			// The active memtable is empty. Only the L0/L1 merge can reach WaitN.
			done := indexCall(func() error { return db.Compact([]byte("a"), []byte("m")) })
			gate := awaitTable(t, gates, done)
			checkEntry(t, db, kept, []byte("original"))
			checkEntry(t, db, key, []byte("recovered"))
			indexOK(t, db.SetSync(other, []byte("concurrent")))
			checkEntry(t, db, other, []byte("concurrent"))
			indexOK(t, gate.ctx.Err())

			if mode == "cancel" {
				cancel()
				awaitIndexCall(t, done)
				checkLevels(0)
				indexOK(t, db.Close())
			} else {
				awaitIndexCall(t, indexCall(db.Close))
				awaitIndexCall(t, done)
				indexOK(t, ctx.Err())
			}
			view := legacyView(t, dir)
			checkEntry(t, view, kept, []byte("original"))
			checkEntry(t, view, key, []byte("recovered"))
			checkEntry(t, view, other, []byte("concurrent"))
		})
	}
}

// A batch larger than WriteBuffer builds a table directly. Closing the
// engine must not discard the transaction while it is writing its table.
func TestTableStorageCloseDuringLargeBatch(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db, gates := gatedIndex(t, ctx, dir, opt.Options{WriteBuffer: 32 << 10})
	b := db.NewBatch()
	value := bytes.Repeat([]byte{1}, 20<<10)
	indexOK(t, b.Set([]byte("a"), value))
	indexOK(t, b.Set([]byte("b"), value))
	write := indexCall(b.WriteSync)
	awaitTable(t, gates, write)
	awaitIndexCall(t, indexCall(db.Close))
	awaitIndexCall(t, write)
	indexOK(t, b.Close())
	indexOK(t, ctx.Err())
	view := legacyView(t, dir)
	checkEntry(t, view, []byte("a"), value)
	checkEntry(t, view, []byte("b"), value)
}

func TestTableStorageCloseDuringWritePause(t *testing.T) {
	dir := t.TempDir()
	legacy, err := dbm.NewGoLevelDB("tx_index", dir)
	indexOK(t, err)
	indexOK(t, legacy.SetSync([]byte("a"), []byte("old")))
	indexOK(t, legacy.Close())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := opt.Options{
		WriteBuffer: 32 << 10, CompactionL0Trigger: 2, WriteL0PauseTrigger: 2,
	}
	db, gates := gatedIndex(t, ctx, dir, opts)
	stats := func() leveldb.DBStats {
		t.Helper()
		var s leveldb.DBStats
		indexOK(t, db.(*database).db.Stats(&s))
		return s
	}

	// Recovery left an L0 table. Force an overlapping flush. A normal
	// rotation only makes a best-effort notification to the worker.
	value := bytes.Repeat([]byte{1}, 20<<10)
	indexOK(t, db.SetSync([]byte("a"), value))
	compact := indexCall(func() error { return db.Compact(nil, nil) })
	deadline := time.After(5 * time.Second)
flush:
	for {
		select {
		case gate := <-gates:
			if n := stats().LevelTablesCounts; len(n) > 0 && n[0] == 2 {
				// Hold the merge. The next rotation must wait for L0.
				break flush
			}
			close(gate.resume)
		case err := <-compact:
			t.Fatalf("compaction did not reach the two-table merge: %v", err)
		case <-deadline:
			t.Fatal("did not reach the L0 merge")
		}
	}
	indexOK(t, db.SetSync([]byte("b"), value))
	write := indexCall(func() error { return db.SetSync([]byte("c"), value) })
	for !stats().WritePaused {
		select {
		case err := <-write:
			t.Fatalf("write bypassed the L0 pause: %v", err)
		case <-deadline:
			t.Fatal("write did not pause")
		default:
			runtime.Gosched()
		}
	}
	awaitIndexCall(t, indexCall(db.Close))
	awaitIndexCall(t, compact)
	awaitIndexCall(t, write)
	indexOK(t, ctx.Err())
	view := legacyView(t, dir)
	for _, key := range []string{"a", "b", "c"} {
		checkEntry(t, view, []byte(key), value)
	}
}
