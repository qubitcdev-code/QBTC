package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	cfg "github.com/cometbft/cometbft/config"
)

func TestThroughputDBScope(t *testing.T) {
	for i, mib := range []int{20, 24, 28, 32, 32} {
		id := identity{Index: i}
		if id.writeBuffer("blockstore") != mib<<20 || id.writeBuffer("tx_index") != 24<<20 {
			t.Fatalf("wrong throughput buffer for node %d", i)
		}
		for _, store := range []string{"state", "evidence", "unknown"} {
			if id.writeBuffer(store) != 0 {
				t.Fatalf("tuned unexpected store %s", store)
			}
		}
	}

	open := labNetwork{throughput: true}.databaseProvider(identity{})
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

func TestThroughputDBRecovery(t *testing.T) {
	const child = "QNR2_TEST_UNCLEAN_DB"
	// Cross two flush boundaries in the block store. Leave an active journal
	// larger than the default 4 MiB threshold in both stores.
	stores := []struct {
		name string
		rows int
	}{{"blockstore", 48}, {"tx_index", 8}}
	normal := labNetwork{}.databaseProvider(identity{})
	tuned := labNetwork{throughput: true}.databaseProvider(identity{})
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
		for _, s := range stores {
			ctx := &cfg.DBContext{ID: s.name, Config: config}
			db, err := tuned(ctx)
			must(err)
			defer db.Close()
			if other, err := normal(ctx); err == nil || other != nil {
				t.Fatal("lost exclusive database lock")
			}
			for i := range s.rows {
				batch := db.NewBatch()
				must(batch.Set([]byte{byte(i)}, row(i)))
				must(batch.Set([]byte("last"), []byte{byte(i)}))
				if i == s.rows-1 {
					// Prune a key written before the first block store flush.
					must(batch.Delete([]byte{0}))
				}
				must(batch.WriteSync())
				must(batch.Close())
			}
			must(db.SetSync([]byte("marker"), []byte("done")))
		}
		must(os.WriteFile(filepath.Join(root, "synced"), []byte("ready"), 0600))
		must(syscall.Kill(os.Getpid(), syscall.SIGKILL))
		// Do not run deferred closes before signal delivery.
		time.Sleep(time.Minute)
		t.Fatal("survived SIGKILL")
	}

	dir := filepath.Join(t.TempDir(), "fresh")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	proc := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestThroughputDBRecovery$")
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
	for _, s := range stores {
		// Verify that the provider actually used a larger buffer. A small
		// journal would leave default-reader compatibility untested.
		files, err := filepath.Glob(filepath.Join(config.DBDir(), s.name+".db", "*.log"))
		must(err)
		var largest int64
		for _, f := range files {
			info, err := os.Stat(f)
			must(err)
			largest = max(largest, info.Size())
		}
		if largest < 5<<20 {
			t.Fatalf("%s did not retain a large journal: %d", s.name, largest)
		}
		check := func(db dbm.DB, marker string) {
			t.Helper()
			if got, err := db.Get([]byte{0}); err != nil || got != nil {
				t.Fatalf("%s recovered a pruned row: %v", s.name, err)
			}
			for i := 1; i < s.rows; i++ {
				got, err := db.Get([]byte{byte(i)})
				if err != nil || !bytes.Equal(got, row(i)) {
					t.Fatalf("%s row %d failed after reopen: %v", s.name, i, err)
				}
			}
			if got, err := db.Get([]byte("last")); err != nil || !bytes.Equal(got, []byte{byte(s.rows - 1)}) {
				t.Fatalf("%s lost batch update: %x %v", s.name, got, err)
			}
			if got, err := db.Get([]byte("marker")); err != nil || string(got) != marker {
				t.Fatalf("%s lost synchronous record: %q %v", s.name, got, err)
			}
		}
		view, err := startupDB(config.DBDir(), s.name)
		if err != nil || view == nil {
			t.Fatalf("read-only recovery: %v", err)
		}
		check(view, "done")
		must(view.Close())

		ctx := &cfg.DBContext{ID: s.name, Config: config}
		marker := "done"
		for _, open := range []cfg.DBProvider{normal, tuned, normal} {
			db, err := open(ctx)
			must(err)
			check(db, marker)
			marker += "!"
			must(db.SetSync([]byte("marker"), []byte(marker)))
			must(db.Close())
		}
	}
}
