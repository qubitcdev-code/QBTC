package qindex

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"

	dbm "github.com/cometbft/cometbft-db"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"
)

// Open uses one shared table output budget for the observer's transaction
// and block event index. Cancel ctx before stopping the node to release waits.
func Open(ctx context.Context, dir string, options opt.Options) (dbm.DB, error) {
	return openWithBudget(ctx, dir, options, newTableBudget())
}

func openWithBudget(ctx context.Context, dir string, options opt.Options, budget writeBudget) (dbm.DB, error) {
	files, err := storage.OpenFile(filepath.Join(dir, "tx_index.db"), options.GetReadOnly())
	if err != nil {
		return nil, err
	}
	wrapped := newTableStorage(ctx, files, budget)
	engine, err := leveldb.Open(wrapped, &options)
	if err != nil {
		// Unlike leveldb.OpenFile, leveldb.Open leaves ownership of the
		// storage and the directory lock with the caller.
		wrapped.Release()
		if closeErr := wrapped.Close(); closeErr != nil {
			return nil, errors.Join(err, closeErr)
		}
		return nil, err
	}
	wrapped.enabled.Store(!options.GetReadOnly())
	return &database{db: engine, storage: wrapped}, nil
}

type tableStorage struct {
	storage.Storage
	ctx     context.Context
	cancel  context.CancelFunc
	budget  writeBudget
	enabled atomic.Bool
}

func newTableStorage(ctx context.Context, files storage.Storage, budget writeBudget) *tableStorage {
	ctx, cancel := context.WithCancel(ctx)
	return &tableStorage{Storage: files, ctx: waitContext{ctx}, cancel: cancel, budget: budget}
}

// Release wakes table writers before DB.Close waits for compaction.
// In-flight writes still complete and report their actual I/O errors.
func (s *tableStorage) Release() { s.cancel() }

func (s *tableStorage) Create(fd storage.FileDesc) (storage.Writer, error) {
	// Journal recovery can build tables during Open. Decide once per
	// file, including when Create overlaps the end of Open.
	pace := fd.Type == storage.TypeTable && s.enabled.Load()
	file, err := s.Storage.Create(fd)
	if err != nil || !pace {
		return file, err
	}
	return &tableWriter{Writer: file, ctx: s.ctx, budget: s.budget}, nil
}
