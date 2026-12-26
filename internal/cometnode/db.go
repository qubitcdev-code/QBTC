// Package cometnode contains QBTC's integration with the CometBFT node lifecycle.
package cometnode

import (
	"sync"

	dbm "github.com/cometbft/cometbft-db"
	cfg "github.com/cometbft/cometbft/config"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// OpenDB provides the CometBFT databases. The v0.40.1 consensus gossip
// goroutines can finish a block-store lookup after Node.OnStop closes its DB.
// Once the block store is closed, late lookups see an unavailable block.
func OpenDB(ctx *cfg.DBContext) (dbm.DB, error) {
	return TableOptions{}.OpenDB(ctx)
}

// TableOptions sets GoLevelDB table sizes in bytes. The zero value uses
// the standard provider. All paths guard late block store reads.
type TableOptions struct {
	WriteBuffer int
	BlockSize   int
}

func (o TableOptions) OpenDB(ctx *cfg.DBContext) (dbm.DB, error) {
	var db dbm.DB
	var err error
	if o != (TableOptions{}) && dbm.BackendType(ctx.Config.DBBackend) == dbm.GoLevelDBBackend {
		db, err = dbm.NewGoLevelDBWithOpts(ctx.ID, ctx.Config.DBDir(), &opt.Options{
			WriteBuffer: o.WriteBuffer, BlockSize: o.BlockSize,
		})
	} else {
		db, err = cfg.DefaultDBProvider(ctx)
	}
	if err != nil {
		return nil, err
	}
	if ctx.ID != "blockstore" {
		return db, nil
	}
	return &blockStoreDB{DB: db}, nil
}

type blockStoreDB struct {
	dbm.DB
	mu     sync.RWMutex
	closed bool
}

func (db *blockStoreDB) Get(key []byte) ([]byte, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, nil
	}
	return db.DB.Get(key)
}

func (db *blockStoreDB) Close() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil
	}
	db.closed = true
	return db.DB.Close()
}
