package qindex

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/syndtr/goleveldb/leveldb/storage"
	"golang.org/x/time/rate"
)

const (
	tableBytesPerSecond = 48 << 20
	tableBurst          = 1 << 20
)

type writeBudget interface {
	WaitN(context.Context, int) error
}

func newTableBudget() *rate.Limiter {
	return rate.NewLimiter(tableBytesPerSecond, tableBurst)
}

// WaitN can refuse a reservation immediately if it would pass a deadline.
// Let the parent's Done signal release the wait when that deadline arrives.
type waitContext struct{ context.Context }

func (waitContext) Deadline() (time.Time, bool) { return time.Time{}, false }

// The engine owns the buffer and may reuse it as soon as Write returns.
// Sync and Close go directly to the original file.
type tableWriter struct {
	storage.Writer
	ctx    context.Context
	budget writeBudget
}

func (w *tableWriter) Write(p []byte) (int, error) {
	written := 0
	for {
		size := min(len(p), tableBurst)
		if size > 0 && w.ctx.Err() == nil {
			if err := w.budget.WaitN(w.ctx, size); err != nil && !errors.Is(err, w.ctx.Err()) {
				return written, err
			}
		}
		n, err := w.Writer.Write(p[:size])
		written += n
		if err != nil {
			return written, err
		}
		// GoLevelDB's table writer only checks the error.
		if n != size {
			return written, io.ErrShortWrite
		}
		if size == len(p) {
			return written, nil
		}
		p = p[size:]
	}
}
