package qindex

import (
	"bufio"
	"bytes"
	"context"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

type interruptedFlush struct {
	allowFirstBlock bool
	entered         chan struct{}
}

func (f *interruptedFlush) WaitN(ctx context.Context, _ int) error {
	// A fresh store has only the first frozen memtable writing a table.
	if f.allowFirstBlock {
		f.allowFirstBlock = false
		return nil
	}
	close(f.entered)
	<-ctx.Done()
	return ctx.Err()
}

func TestInterruptedTableFlushRecovery(t *testing.T) {
	t.Run("new-table", func(t *testing.T) { crashDuringFlush(t, false) })
	t.Run("partial-table", func(t *testing.T) { crashDuringFlush(t, true) })
}

func crashDuringFlush(t *testing.T, partial bool) {
	const child = "QINDEX_TEST_CRASH_DIR"
	const ready = "synced during table wait\n"
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	options := opt.Options{WriteBuffer: 32 << 10}
	key := func(i int) []byte { return []byte{byte(i)} }
	var rows [9][]byte
	rng := rand.NewChaCha8([32]byte{1})
	for i := range rows {
		rows[i] = make([]byte, 4<<10)
		_, err := rng.Read(rows[i])
		must(err)
	}
	update := []byte("replacement")

	if dir := os.Getenv(child); dir != "" {
		if !filepath.IsAbs(dir) || filepath.Base(dir) != "fresh" {
			t.Fatal("expected an absolute test directory")
		}
		must(os.Mkdir(dir, 0700))
		gate := &interruptedFlush{allowFirstBlock: partial, entered: make(chan struct{})}
		db, err := openWithBudget(ctx, dir, options, gate)
		must(err)
		// Seven rows fit. The eighth forces rotation including key overhead.
		// Each batch fits by itself, so the engine must journal it.
		for i := range 8 {
			b := db.NewBatch()
			must(b.Set(key(i), rows[i]))
			must(b.WriteSync())
			must(b.Close())
		}
		<-gate.entered
		// Synchronize a deletion, an overwrite and a new row in the active
		// journal while the frozen journal still backs the unfinished table.
		b := db.NewBatch()
		must(b.Delete(key(0)))
		must(b.Set(key(1), update))
		must(b.Set(key(8), rows[8]))
		must(b.WriteSync())
		must(b.Close())
		_, err = os.Stdout.WriteString(ready)
		must(err)
		<-ctx.Done()
		t.Fatal("parent did not kill the writer")
	}

	dir := filepath.Join(t.TempDir(), "fresh")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), child+"="+dir)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	must(err)
	must(cmd.Start())
	line, readErr := bufio.NewReader(out).ReadString('\n')
	killErr := cmd.Process.Kill()
	waitErr := cmd.Wait()
	if line != ready || readErr != nil || killErr != nil || waitErr == nil || ctx.Err() != nil {
		t.Fatalf("expected hard kill during flush, got %q (read %v, kill %v, wait %v, context %v)",
			line, readErr, killErr, waitErr, ctx.Err())
	}
	path := filepath.Join(dir, "tx_index.db")
	logs, err := filepath.Glob(filepath.Join(path, "*.log"))
	must(err)
	tables, err := filepath.Glob(filepath.Join(path, "*.ldb"))
	must(err)
	if len(logs) != 2 || len(tables) != 1 {
		t.Fatalf("expected two journals and one unfinished table, got %d and %d", len(logs), len(tables))
	}
	info, err := os.Stat(tables[0])
	must(err)
	if (info.Size() > 0) != partial {
		t.Fatalf("unexpected table length %d at crash (partial=%v)", info.Size(), partial)
	}

	// Both writable readers must replay the original crash image independently.
	copyDir := t.TempDir()
	must(os.CopyFS(copyDir, os.DirFS(dir)))
	rows[0], rows[1] = nil, update
	check := func(name string, db dbm.DB, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s open: %v", name, err)
		}
		defer func() { must(db.Close()) }()
		for i, want := range rows {
			got, err := db.Get(key(i))
			if err != nil || !bytes.Equal(got, want) || (got == nil) != (want == nil) {
				t.Fatalf("%s failed to recover key %d: %v", name, i, err)
			}
		}
	}
	ro := &opt.Options{ReadOnly: true, ErrorIfMissing: true}
	view, err := dbm.NewGoLevelDBWithOpts("tx_index", dir, ro)
	check("stock read-only", view, err)
	legacy, err := dbm.NewGoLevelDB("tx_index", dir)
	check("legacy", legacy, err)
	paced, err := Open(t.Context(), copyDir, options)
	check("paced", paced, err)
	view, err = dbm.NewGoLevelDBWithOpts("tx_index", copyDir, ro)
	check("stock after paced recovery", view, err)
}
