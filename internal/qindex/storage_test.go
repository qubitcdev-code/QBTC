package qindex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"
)

func createPaceFile(t *testing.T, s storage.Storage, kind storage.FileType, num int64) storage.Writer {
	t.Helper()
	w, err := s.Create(storage.FileDesc{Type: kind, Num: num})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestTableStorageCloseDuringFlush(t *testing.T) {
	// DB.Close joins the frozen memtable writer. If Release happens only
	// after the engine closes, neither the writer nor Close can return.
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	wait := paceWait(func(ctx context.Context, _ int) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	})
	db, err := openWithBudget(ctx, dir, opt.Options{WriteBuffer: 32 << 10}, wait)
	indexOK(t, err)
	// With key overhead the fourth record rotates the original journal.
	row := make([]byte, 8<<10)
	for i := range 4 {
		indexOK(t, db.SetSync([]byte{byte(i)}, row))
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("table writer did not reach the output budget")
	}
	closed := make(chan error, 1)
	go func() { closed <- db.Close() }()
	select {
	case err := <-closed:
		indexOK(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("close waited on its own table budget")
	}
	if ctx.Err() != nil {
		t.Fatal("database close canceled the host context")
	}
	view, err := dbm.NewGoLevelDBWithOpts("tx_index", dir, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	indexOK(t, err)
	defer view.Close()
	for i := range 4 {
		checkEntry(t, view, []byte{byte(i)}, row)
	}
}

func TestTableStorageSelection(t *testing.T) {
	var calls int
	s := newTableStorage(t.Context(), storage.NewMemStorage(), paceWait(func(context.Context, int) error {
		calls++
		return nil
	}))
	defer s.Release()
	replay := createPaceFile(t, s, storage.TypeTable, 1)
	s.enabled.Store(true)
	write := func(w storage.Writer, want int) {
		t.Helper()
		if n, err := w.Write([]byte("row")); n != 3 || err != nil {
			t.Fatal("write", n, err)
		}
		if err := w.Sync(); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if calls != want {
			t.Fatalf("budget used %d times, want %d", calls, want)
		}
	}
	write(replay, 0)
	for _, kind := range []storage.FileType{storage.TypeManifest, storage.TypeJournal, storage.TypeTemp} {
		write(createPaceFile(t, s, kind, 2), 0)
	}
	write(createPaceFile(t, s, storage.TypeTable, 3), 1)
	s.Release()
	write(createPaceFile(t, s, storage.TypeTable, 4), 1)
}

func TestTableStorageOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tx_index.db")
	ctx := t.Context()
	view := opt.Options{ReadOnly: true, ErrorIfMissing: true}
	if db, err := Open(ctx, dir, view); db != nil || !os.IsNotExist(err) {
		t.Fatal("read-only open created a missing index", err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(ctx, dir, opt.Options{}); db != nil || err == nil {
		t.Fatal("opened an obstructed index")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// A failure in leveldb.Open occurs after storage.OpenFile has taken
	// the directory lock. The stock provider must immediately be able to open.
	if db, err := Open(ctx, dir, opt.Options{ErrorIfMissing: true}); db != nil || !os.IsNotExist(err) {
		t.Fatal("unexpected missing database result", err)
	}
	legacy, err := dbm.NewGoLevelDB("tx_index", dir)
	if err != nil {
		t.Fatal(err)
	}
	if db, err := Open(ctx, dir, opt.Options{}); db != nil || err == nil {
		t.Fatal("second writer obtained the directory lock")
	}
	key := []byte("height")
	if err := legacy.SetSync(key, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening this journal read-only must not create a table. A normal
	// reopen must create it during recovery without charging the live budget.
	var calls atomic.Int32
	wait := paceWait(func(context.Context, int) error { calls.Add(1); return nil })
	for _, options := range []opt.Options{view, {ErrorIfMissing: true}} {
		db, err := openWithBudget(ctx, dir, options, wait)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := db.Get(key); err != nil || string(got) != "old" {
			t.Fatal("missing journal entry", string(got), err)
		}
		err = db.SetSync(key, []byte("new"))
		if options.ReadOnly && !errors.Is(err, leveldb.ErrReadOnly) || !options.ReadOnly && err != nil {
			t.Fatal("incorrect write access", err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		tables, err := filepath.Glob(filepath.Join(path, "*.ldb"))
		if err != nil || (len(tables) == 0) != options.ReadOnly || calls.Load() != 0 {
			t.Fatal("unexpected table creation or paced recovery", tables, calls.Load(), err)
		}
	}
	legacy, err = dbm.NewGoLevelDB("tx_index", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if got, err := legacy.Get(key); err != nil || string(got) != "new" {
		t.Fatal("missing synchronized update", string(got), err)
	}
}
