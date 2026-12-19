package qtree

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// Compare the previous 4,096-record Apply loop with direct reconstruction.
// A synthetic ordered ID suffix isolates index cost.
func BenchmarkSnapshotBuild(b *testing.B) {
	for _, ids := range []int{33000, 198000} {
		keys := make([]string, ids)
		for i := range keys {
			keys[i] = layoutKey('I', i)
		}
		slices.Sort(keys)
		value := []byte{1}
		scan := func(visit func([]byte, []byte) error) error {
			for _, k := range keys {
				if err := visit([]byte(k), value); err != nil {
					return err
				}
			}
			return nil
		}
		want, err := SnapshotRoot(ids, scan)
		if err != nil {
			b.Fatal(err)
		}
		for _, page := range []int{4096, 16384} {
			for _, mode := range []string{"incremental", "direct"} {
				b.Run(fmt.Sprintf("ids=%d/page=%d/%s", ids, page, mode), func(b *testing.B) {
					benchmarkSnapshotBuild(b, ids, scan, want, page, mode)
				})
			}
		}
	}
}

func benchmarkSnapshotBuild(b *testing.B, count int, scan snapshotScan, want digest, page int, mode string) {
	var pages, writes, size int64
	dir := b.TempDir()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		path := filepath.Join(dir, "tree.db")
		db := layoutDatabase(b, path, page, false)
		before := db.Stats().TxStats
		b.StartTimer()
		if mode == "incremental" {
			if err := db.Update(InitPaths); err != nil {
				b.Fatal(err)
			}
			changes := make(map[string][]byte, 4096)
			// The benchmark supplies one immutable ID marker throughout.
			err := scan(func(k, v []byte) error {
				changes[string(k)] = v
				if len(changes) == 4096 {
					apply(b, db, changes, false)
					clear(changes)
				}
				return nil
			})
			if err != nil {
				b.Fatal(err)
			}
			if len(changes) != 0 {
				apply(b, db, changes, false)
			}
		} else if err := RebuildSnapshot(db, count, scan, want); err != nil {
			b.Fatal(err)
		}
		if err := db.View(func(tx *bolt.Tx) error {
			got, err := Audit(tx)
			if err == nil && got != want {
				return corrupt
			}
			return err
		}); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		after := db.Stats().TxStats
		pages += after.GetPageAlloc() - before.GetPageAlloc()
		writes += after.GetWrite() - before.GetWrite()
		if err := db.Close(); err != nil {
			b.Fatal(err)
		}
		st, err := os.Stat(path)
		if err != nil {
			b.Fatal(err)
		}
		size += st.Size()
		if err := os.Remove(path); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(pages)/float64(b.N), "page-B/op")
	b.ReportMetric(float64(writes)/float64(b.N), "writes/op")
	b.ReportMetric(float64(size)/float64(b.N), "file-B/op")
}
