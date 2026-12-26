package qindex

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/syndtr/goleveldb/leveldb/storage"
)

type paceWait func(context.Context, int) error

func (f paceWait) WaitN(ctx context.Context, n int) error { return f(ctx, n) }

type paceFile struct {
	io.Writer
	syncErr, closeErr error
}

func (f paceFile) Sync() error  { return f.syncErr }
func (f paceFile) Close() error { return f.closeErr }

func TestTablePaceSharedBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		files := newTableStorage(t.Context(), storage.NewMemStorage(), newTableBudget())
		defer files.Release()
		files.enabled.Store(true)
		first := createPaceFile(t, files, storage.TypeTable, 1)
		defer first.Close()
		second := createPaceFile(t, files, storage.TypeTable, 2)
		defer second.Close()
		payload := make([]byte, 1<<20)
		write := func(w storage.Writer, n int, want time.Duration) {
			t.Helper()
			start := time.Now()
			if got, err := w.Write(payload[:n]); err != nil || got != n || time.Since(start) != want {
				t.Fatalf("write %d: got %d in %v, want %v, error %v", n, got, time.Since(start), want, err)
			}
		}
		write(first, 1<<20, 0)
		// At 48 MiB/s, 768 KiB takes exactly 1/64 of a second.
		write(second, 768<<10, time.Second/64)
		time.Sleep(time.Second)
		write(second, 1<<20, 0)
		write(first, 768<<10, time.Second/64)
	})
}

func TestTablePaceRelease(t *testing.T) {
	for _, mode := range []string{"host", "storage", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
				defer cancel()
				files := newTableStorage(ctx, storage.NewMemStorage(), newTableBudget())
				defer files.Release()
				files.enabled.Store(true)
				w := createPaceFile(t, files, storage.TypeTable, 1)
				p := bytes.Repeat([]byte{7}, 2*tableBurst+1)
				start := time.Now()
				type result struct {
					n   int
					err error
				}
				done := make(chan result, 1)
				go func() {
					n, err := w.Write(p)
					done <- result{n, err}
				}()
				synctest.Wait()
				select {
				case got := <-done:
					t.Fatal("write returned before release", got)
				default:
				}
				var elapsed time.Duration
				switch mode {
				case "host":
					cancel()
				case "storage":
					files.Release()
				case "deadline":
					elapsed = time.Millisecond
					time.Sleep(elapsed)
				}
				if got := <-done; got.n != len(p) || got.err != nil || time.Since(start) != elapsed {
					t.Fatal("release failed to complete the write", got, time.Since(start))
				}
				if err := w.Sync(); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				r, err := files.Open(storage.FileDesc{Type: storage.TypeTable, Num: 1})
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, p) {
					t.Fatal("missing bytes after release", len(got), err)
				}
			})
		})
	}
}

func TestTablePaceReleasePreservesFileError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wait := paceWait(func(ctx context.Context, _ int) error {
		cancel()
		return ctx.Err()
	})
	fault := errors.New("output failed during shutdown")
	file := paceFile{Writer: paceWrite(func([]byte) (int, error) { return 1, fault })}
	w := &tableWriter{Writer: file, ctx: ctx, budget: wait}
	if n, err := w.Write([]byte("abc")); n != 1 || err != fault {
		t.Fatal("shutdown changed the file error", n, err)
	}
}

type paceWrite func([]byte) (int, error)

func (f paceWrite) Write(p []byte) (int, error) { return f(p) }

func TestTablePaceWriteBoundaries(t *testing.T) {
	fault := errors.New("file write failed")
	syncErr, closeErr := errors.New("sync failed"), errors.New("close failed")
	const b = 1 << 20
	data := make([]byte, 2*b+9)
	for i := range data {
		data[i] = byte(i % 251)
	}
	for _, tc := range []struct {
		name           string
		size, accepted int
		writeErr, want error
		chunks         []int
	}{
		{"empty", 0, 0, nil, nil, nil},
		{"below", b - 1, b - 1, nil, nil, []int{b - 1}},
		{"exact", b, b, nil, nil, []int{b}},
		{"above", b + 1, b + 1, nil, nil, []int{b, 1}},
		{"tail", 2*b + 9, 2*b + 9, nil, nil, []int{b, b, 9}},
		{"first short", b + 1, 0, nil, io.ErrShortWrite, []int{b}},
		{"second short", 2*b + 9, b + 5, nil, io.ErrShortWrite, []int{b, b}},
		{"full with error", b + 1, b, fault, fault, []int{b}},
		{"partial with error", 2*b + 9, b + 2, fault, fault, []int{b, b}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var waits []int
			var written, calls int
			wait := paceWait(func(_ context.Context, n int) error {
				waits = append(waits, n)
				return nil
			})
			write := paceWrite(func(p []byte) (int, error) {
				if len(p) > 0 && (len(waits) != calls+1 || waits[calls] != len(p)) {
					t.Fatal("write without a matching reservation")
				}
				calls++
				if !bytes.Equal(p, data[written:written+len(p)]) {
					t.Fatal("changed or repeated bytes")
				}
				n := min(tc.accepted-written, len(p))
				written += n
				if written == tc.accepted {
					return n, tc.writeErr
				}
				return n, nil
			})
			w := &tableWriter{Writer: paceFile{write, syncErr, closeErr}, ctx: t.Context(), budget: wait}
			n, err := w.Write(data[:tc.size])
			if n != tc.accepted || written != n || err != tc.want || !slices.Equal(waits, tc.chunks) {
				t.Fatalf("wrote %d, returned %d, error %v, waits %v", written, n, err, waits)
			}
			if w.Sync() != syncErr || w.Close() != closeErr || !slices.Equal(waits, tc.chunks) {
				t.Fatal("altered sync or close behavior")
			}
		})
	}
}
