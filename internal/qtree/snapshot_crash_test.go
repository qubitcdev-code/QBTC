//go:build unix

package qtree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Kill only the test child, after a real commit and before it can start
// another transaction. The parent checks the surviving record and node counts.
func TestSnapshotBuildCrash(t *testing.T) {
	const count = 4097
	if cut := os.Getenv("QNR2_TEST_SNAPSHOT_CUT"); cut != "" {
		path := os.Getenv("QNR2_TEST_SNAPSHOT_FILE")
		if path == "" {
			t.Fatal("missing child database path")
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("expected a fresh database")
		}
		db := open(t, path)
		scan := scanTestRows(count)
		want, err := SnapshotRoot(count, scan)
		if err != nil {
			t.Fatal(err)
		}
		committed := 0
		writer := snapshotWriter{update: func(write func(*bolt.Tx) error) error {
			if err := db.Update(write); err != nil {
				return err
			}
			committed++
			if fmt.Sprint(committed) == cut {
				if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
					return err
				}
				time.Sleep(time.Minute)
				return errors.New("child survived SIGKILL")
			}
			return nil
		}}
		t.Fatal("child failed to stop at the requested commit", writer.build(count, scan, want))
	}
	for _, tc := range []struct {
		cut, rows, nodes int
	}{{2, 4096, 0}, {4, count, 4096}, {6, count, 2*count - 1}} {
		t.Run(fmt.Sprint(tc.cut), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "partial.db")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSnapshotBuildCrash$")
			cmd.Env = append(os.Environ(), "QNR2_TEST_SNAPSHOT_FILE="+path, fmt.Sprintf("QNR2_TEST_SNAPSHOT_CUT=%d", tc.cut))
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if ctx.Err() != nil || !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("expected SIGKILL, got %v: %s", err, out)
			}
			db := open(t, path)
			requireIncomplete(t, db)
			if err := db.View(func(tx *bolt.Tx) error {
				rows := tx.Bucket(records).Stats().KeyN
				nodes := tx.Bucket(paths).Stats().KeyN
				if rows != tc.rows || nodes != tc.nodes {
					return fmt.Errorf("unexpected committed prefix of %d records and %d nodes", rows, nodes)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
