package qindex

import (
	"bytes"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	dbm "github.com/cometbft/cometbft-db"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"
)

func indexOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Exercise the same public contract against the pinned provider and the
// custom-storage adapter. Keep their files independent.
func checkProviders(t *testing.T, run func(*testing.T, dbm.DB)) {
	t.Helper()
	for _, provider := range []string{"original", "paced"} {
		t.Run(provider, func(t *testing.T) {
			var d dbm.DB
			var err error
			if provider == "original" {
				d, err = dbm.NewGoLevelDB("tx_index", t.TempDir())
			} else {
				d, err = Open(t.Context(), t.TempDir(), opt.Options{})
			}
			indexOK(t, err)
			t.Cleanup(func() { indexOK(t, d.Close()) })
			run(t, d)
		})
	}
}

func checkEntry(t *testing.T, d dbm.DB, key, want []byte) {
	t.Helper()
	got, err := d.Get(key)
	indexOK(t, err)
	has, err := d.Has(key)
	indexOK(t, err)
	if !bytes.Equal(got, want) || (got == nil) != (want == nil) || has != (want != nil) {
		t.Fatalf("key %q: got %#v, present %v, want %#v", key, got, has, want)
	}
}

func TestDatabaseParity(t *testing.T) {
	checkProviders(t, func(t *testing.T, d dbm.DB) {
		key := []byte("index")
		for _, bad := range [][]byte{nil, {}} {
			if _, err := d.Get(bad); err == nil {
				t.Fatal("Get accepted an empty key")
			}
			if _, err := d.Has(bad); err == nil {
				t.Fatal("Has accepted an empty key")
			}
			if d.Set(bad, key) == nil || d.SetSync(bad, key) == nil ||
				d.Delete(bad) == nil || d.DeleteSync(bad) == nil {
				t.Fatal("write accepted an empty key")
			}
		}
		if d.Set(key, nil) == nil || d.SetSync(key, nil) == nil {
			t.Fatal("stored nil value")
		}
		checkEntry(t, d, key, nil)
		indexOK(t, d.Set(key, []byte{}))
		checkEntry(t, d, key, []byte{})
		indexOK(t, d.DeleteSync(key))
		checkEntry(t, d, key, nil)
		indexOK(t, d.SetSync(key, []byte("value")))
		indexOK(t, d.Compact(nil, nil))
		checkEntry(t, d, key, []byte("value"))
		stats := d.Stats()
		for _, suffix := range []string{"stats", "sstables", "alivesnaps", "aliveiters", "openedtables", "cachedblock", "blockpool"} {
			if _, ok := stats["leveldb."+suffix]; !ok {
				t.Fatalf("missing %s statistics", suffix)
			}
		}
		indexOK(t, d.Delete(key))
		indexOK(t, d.Delete(key))
		checkEntry(t, d, key, nil)
	})
}

func TestDatabaseClosed(t *testing.T) {
	d, err := Open(t.Context(), t.TempDir(), opt.Options{})
	indexOK(t, err)
	t.Cleanup(func() { indexOK(t, d.Close()) })
	key := []byte("k")
	b := d.NewBatch()
	defer b.Close()
	indexOK(t, b.Set(key, key))
	indexOK(t, d.Print())
	if d.Stats()["leveldb.aliveiters"] != "0" {
		t.Fatal("Print retained an iterator")
	}
	indexOK(t, d.Close())
	if stats := d.Stats(); len(stats) != 0 {
		t.Fatalf("unexpected statistics after close: %v", stats)
	}
	_, get := d.Get(key)
	_, has := d.Has(key)
	for _, err := range []error{get, has, d.SetSync(key, key), d.Delete(key), b.WriteSync(), d.Print(), d.Compact(nil, nil)} {
		if !errors.Is(err, leveldb.ErrClosed) {
			t.Fatalf("closed operation returned %v", err)
		}
	}
	for _, scan := range []func([]byte, []byte) (dbm.Iterator, error){d.Iterator, d.ReverseIterator} {
		it, err := scan(nil, nil)
		indexOK(t, err)
		if it.Valid() || !errors.Is(it.Error(), leveldb.ErrClosed) {
			t.Fatalf("closed iterator lost the backend error: %v", it.Error())
		}
		indexOK(t, it.Close())
	}
}

type failingClose struct {
	storage.Storage
	releases, closes atomic.Int32
	err              error
}

func (s *failingClose) Release() { s.releases.Add(1) }

func (s *failingClose) Close() error {
	s.closes.Add(1)
	return errors.Join(s.err, s.Storage.Close())
}

func TestDatabaseConcurrentClose(t *testing.T) {
	s := &failingClose{Storage: storage.NewMemStorage(), err: errors.New("storage close failure")}
	engine, err := leveldb.Open(s, nil)
	indexOK(t, err)
	d := &database{db: engine, storage: s}
	// Simulate an engine error as well. Storage still belongs to the adapter.
	indexOK(t, engine.Close())
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			err := d.Close()
			if !errors.Is(err, leveldb.ErrClosed) || !errors.Is(err, s.err) {
				t.Errorf("incomplete close error: %v", err)
			}
		})
	}
	wg.Wait()
	if s.releases.Load() != 1 || s.closes.Load() != 1 {
		t.Fatal("failed to release the budget and close storage exactly once")
	}
}
