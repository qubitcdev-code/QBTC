package cometnode

import (
	"bytes"
	"sync"
	"testing"

	dbm "github.com/cometbft/cometbft-db"
	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/store"
)

func TestBlockStoreLookupsDuringShutdown(t *testing.T) {
	t.Run("default", func(t *testing.T) { checkShutdown(t, OpenDB) })
	t.Run("buffered", func(t *testing.T) {
		checkShutdown(t, func(ctx *cfg.DBContext) (dbm.DB, error) {
			return TableOptions{WriteBuffer: 8 << 20}.OpenDB(ctx)
		})
	})
}

func checkShutdown(t *testing.T, provider cfg.DBProvider) {
	config := cfg.DefaultConfig().SetRoot(t.TempDir())
	db, err := provider(&cfg.DBContext{ID: "blockstore", Config: config})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	blocks := store.NewBlockStore(db)
	key, value := []byte("key"), []byte("committed block record")
	if err := db.SetSync(key, value); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Get(key); err != nil || !bytes.Equal(got, value) {
		t.Fatalf("running block store returned %q, error %v", got, err)
	}

	start := make(chan struct{})
	var readers sync.WaitGroup
	for range 12 {
		readers.Go(func() {
			<-start
			for range 32 {
				got, err := db.Get(key)
				if err != nil || (got != nil && !bytes.Equal(got, value)) {
					t.Errorf("block store returned %q while stopping, error %v", got, err)
					return
				}
			}
		})
	}
	close(start)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	readers.Wait()
	if got, err := db.Get(key); err != nil || got != nil {
		t.Fatalf("late block store lookup returned %q, error %v", got, err)
	}
	if blocks.LoadSeenCommit(1) != nil {
		t.Fatal("late consensus lookup returned a commit from a closed block store")
	}

	reopened, err := OpenDB(&cfg.DBContext{ID: "blockstore", Config: config})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got, err := reopened.Get(key); err != nil || !bytes.Equal(got, value) {
		t.Fatalf("reopened block store returned %q, error %v", got, err)
	}
}
