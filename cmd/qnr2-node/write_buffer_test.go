package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/libs/pubsub/query"
	blockkv "github.com/cometbft/cometbft/state/indexer/block/kv"
	"github.com/cometbft/cometbft/state/txindex"
	"github.com/cometbft/cometbft/state/txindex/kv"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/qindex"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

func TestThroughputDBScope(t *testing.T) {
	for i, mib := range []int{20, 24, 28, 32, 32} {
		id := identity{Index: i}
		index := cometnode.TableOptions{WriteBuffer: 24 << 20}
		if i == validators {
			index = cometnode.TableOptions{WriteBuffer: 64 << 20, BlockSize: 16 << 10}
		}
		if id.tableOptions("blockstore") != (cometnode.TableOptions{WriteBuffer: mib << 20}) ||
			id.tableOptions("tx_index") != index {
			t.Fatalf("wrong throughput buffer for node %d", i)
		}
		for _, store := range []string{"state", "evidence", "unknown"} {
			if id.tableOptions(store) != (cometnode.TableOptions{}) {
				t.Fatalf("tuned unexpected store %s", store)
			}
		}
	}

	open := labNetwork{throughput: true}.databaseProvider(t.Context(), identity{})
	config := cfg.DefaultConfig().SetRoot(t.TempDir())
	ctx := &cfg.DBContext{ID: "blockstore", Config: config}
	if err := os.WriteFile(config.DBDir(), []byte("obstruction"), 0600); err != nil {
		t.Fatal(err)
	}
	if db, err := open(ctx); err == nil || db != nil {
		t.Fatalf("opened obstructed store: %T, %v", db, err)
	}
	config.DBBackend = string(dbm.MemDBBackend)
	db, err := open(ctx)
	if err != nil {
		t.Fatal("ignored configured memory backend", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestObserverTablePacingScope(t *testing.T) {
	ref, err := qindex.Open(t.Context(), t.TempDir(), opt.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ref.Close(); err != nil {
		t.Fatal(err)
	}
	fast := labNetwork{throughput: true}
	observer := identity{Index: validators}
	for _, tc := range []struct {
		label, store  string
		network       labNetwork
		id            identity
		memory, paced bool
	}{
		{"observer", "tx_index", fast, observer, false, true},
		{"memory", "tx_index", fast, observer, true, false},
		{"state", "state", fast, observer, false, false},
		{"evidence", "evidence", fast, observer, false, false},
		{"blocks", "blockstore", fast, observer, false, false},
		{"validator", "tx_index", fast, identity{Index: validators - 1}, false, false},
		{"normal", "tx_index", labNetwork{}, observer, false, false},
		{"soak", "tx_index", labNetwork{soak: true}, observer, false, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			config := cfg.DefaultConfig().SetRoot(t.TempDir())
			if tc.memory {
				config.DBBackend = string(dbm.MemDBBackend)
			}
			ctx := &cfg.DBContext{ID: tc.store, Config: config}
			open := tc.network.databaseProvider(t.Context(), tc.id)
			store, err := open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, mem := store.(*dbm.MemDB)
			if (reflect.TypeOf(store) == reflect.TypeOf(ref)) != tc.paced || mem != tc.memory {
				t.Errorf("unexpected provider %T", store)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestThroughputDBRecovery(t *testing.T) {
	observer := identity{Index: validators}
	normal := labNetwork{}.databaseProvider(t.Context(), observer)
	tuned := labNetwork{throughput: true}.databaseProvider(t.Context(), observer)
	legacy := cometnode.TableOptions{WriteBuffer: 24 << 20}
	// Force at least one flush. The tuned index must also leave an
	// active journal larger than the previous 24 MiB threshold.
	for _, tc := range []struct {
		name, store    string
		writer, reader cfg.DBProvider
		rows, minMiB   int
	}{
		{"blocks", "blockstore", tuned, normal, 76, 5},
		{"tuned", "tx_index", tuned, normal, 96, 25},
		{"legacy", "tx_index", legacy.OpenDB, tuned, 36, 5},
		{"default", "tx_index", normal, tuned, 11, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			crashTable(t, tc.store, tc.rows, tc.minMiB, tc.writer, tc.reader)
		})
	}
}

func crashTable(t *testing.T, name string, rows, minMiB int, writer, reader cfg.DBProvider) {
	const child = "QNR2_TEST_UNCLEAN_DB"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	row := func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, 1<<20) }
	if root := os.Getenv(child); root != "" {
		if !filepath.IsAbs(root) || filepath.Base(root) != "fresh" {
			t.Fatal("expected an absolute test database path")
		}
		must(os.Mkdir(root, 0700))
		config := cfg.DefaultConfig().SetRoot(root)
		ctx := &cfg.DBContext{ID: name, Config: config}
		db, err := writer(ctx)
		must(err)
		defer db.Close()
		if other, err := reader(ctx); err == nil || other != nil {
			t.Fatal("lost exclusive database lock")
		}
		for i := range rows {
			batch := db.NewBatch()
			must(batch.Set([]byte{byte(i)}, row(i)))
			must(batch.Set([]byte("last"), []byte{byte(i)}))
			if i == rows-1 {
				// Prune a key written before the first flush.
				must(batch.Delete([]byte{0}))
			}
			must(batch.WriteSync())
			must(batch.Close())
		}
		must(db.SetSync([]byte("marker"), []byte("done")))
		must(os.WriteFile(filepath.Join(root, "synced"), []byte("ready"), 0600))
		must(syscall.Kill(os.Getpid(), syscall.SIGKILL))
		// Do not run deferred closes before signal delivery.
		time.Sleep(time.Minute)
		t.Fatal("survived SIGKILL")
	}

	dir := filepath.Join(t.TempDir(), "fresh")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	proc := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	proc.Env = append(os.Environ(), child+"="+dir)
	deadline, _ := ctx.Deadline()
	output, err := proc.CombinedOutput()
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		t.Fatalf("missed crash deadline: %v %s", err, output)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected unclean shutdown: %v %s", err, output)
	}
	if marker, err := os.ReadFile(filepath.Join(dir, "synced")); err != nil || string(marker) != "ready" {
		t.Fatal("child did not reach the crash boundary")
	}
	config := cfg.DefaultConfig().SetRoot(dir)
	files, err := filepath.Glob(filepath.Join(config.DBDir(), name+".db", "*.log"))
	must(err)
	var largest int64
	for _, f := range files {
		info, err := os.Stat(f)
		must(err)
		largest = max(largest, info.Size())
	}
	if largest < int64(minMiB)<<20 {
		t.Fatalf("%s did not retain the expected journal: %d", name, largest)
	}
	check := func(db dbm.DB, marker string) {
		t.Helper()
		if got, err := db.Get([]byte{0}); err != nil || got != nil {
			t.Fatalf("%s recovered a pruned row: %v", name, err)
		}
		for i := 1; i < rows; i++ {
			got, err := db.Get([]byte{byte(i)})
			if err != nil || !bytes.Equal(got, row(i)) {
				t.Fatalf("%s row %d failed after reopen: %v", name, i, err)
			}
		}
		if got, err := db.Get([]byte("last")); err != nil || !bytes.Equal(got, []byte{byte(rows - 1)}) {
			t.Fatalf("%s lost batch update: %x %v", name, got, err)
		}
		if got, err := db.Get([]byte("marker")); err != nil || string(got) != marker {
			t.Fatalf("%s lost synchronous record: %q %v", name, got, err)
		}
	}
	view, err := startupDB(config.DBDir(), name)
	if err != nil || view == nil {
		t.Fatalf("read-only recovery: %v", err)
	}
	check(view, "done")
	must(view.Close())

	dbCtx := &cfg.DBContext{ID: name, Config: config}
	marker := "done"
	for _, open := range []cfg.DBProvider{reader, writer, reader} {
		db, err := open(dbCtx)
		must(err)
		check(db, marker)
		marker += "!"
		must(db.SetSync([]byte("marker"), []byte(marker)))
		must(db.Close())
	}
}

func TestObserverIndexAcrossTableSizes(t *testing.T) {
	id := identity{Index: validators}
	normal := labNetwork{}.databaseProvider(t.Context(), id)
	tuned := labNetwork{throughput: true}.databaseProvider(t.Context(), id)
	legacy := cometnode.TableOptions{WriteBuffer: 24 << 20}
	ctx := &cfg.DBContext{ID: "tx_index", Config: cfg.DefaultConfig().SetRoot(t.TempDir())}
	const count = 32
	// Several signed-transfer-sized values share a table block. Hash
	// keys and height keys must survive a change in either direction.
	record := func(h int64, i uint32) types.Tx {
		return bytes.Repeat([]byte{byte(h), byte(i)}, 2700)
	}
	for round, open := range []cfg.DBProvider{legacy.OpenDB, tuned, normal, tuned, legacy.OpenDB} {
		func() {
			db, err := open(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}()
			index := kv.NewTxIndex(db)
			// CometBFT stores both indexes in tx_index.db.
			blocks := blockkv.New(dbm.NewPrefixDB(db, []byte("block_events")))
			height := int64(round + 1)
			if err := blocks.Index(types.EventDataNewBlockEvents{Height: height}); err != nil {
				t.Fatal(err)
			}
			batch := txindex.NewBatch(count)
			for i := range uint32(count) {
				if err := batch.Add(&abci.TxResult{Height: height, Index: i, Tx: record(height, i)}); err != nil {
					t.Fatal(err)
				}
			}
			if err := index.AddBatch(batch); err != nil {
				t.Fatal(err)
			}
			if err := db.Compact(nil, nil); err != nil {
				t.Fatal(err)
			}
			for h := int64(1); h <= height; h++ {
				if found, err := blocks.Has(h); err != nil || !found {
					t.Fatalf("missing block index at height %d: %v", h, err)
				}
				rows, err := index.Search(t.Context(), query.MustCompile(fmt.Sprintf("tx.height = %d", h)))
				if err != nil || len(rows) != count {
					t.Fatalf("height %d: got %d results, %v", h, len(rows), err)
				}
				var seen [count]bool
				for _, r := range rows {
					if r == nil || r.Height != h || r.Index >= count || seen[r.Index] {
						t.Fatalf("wrong or repeated search result for height %d", h)
					}
					seen[r.Index] = true
					want := record(h, r.Index)
					got, err := index.Get(want.Hash())
					if err != nil || got == nil || got.Height != h || got.Index != r.Index ||
						!bytes.Equal(got.Tx, want) || !bytes.Equal(r.Tx, want) {
						t.Fatalf("lookup failed at %d/%d: %v", h, r.Index, err)
					}
				}
			}
		}()
	}
}
