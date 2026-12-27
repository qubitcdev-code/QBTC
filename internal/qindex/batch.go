package qindex

import (
	"errors"

	dbm "github.com/cometbft/cometbft-db"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

var errClosedBatch = errors.New("batch has been written or closed")

type batch struct {
	db  *database
	ops leveldb.Batch
}

func (d *database) NewBatch() dbm.Batch { return &batch{db: d} }

func (b *batch) Set(key, value []byte) error {
	if err := validateEntry(key, value); err != nil {
		return err
	}
	if b.db == nil {
		return errClosedBatch
	}
	b.ops.Put(key, value)
	return nil
}

func (b *batch) Delete(key []byte) error {
	if len(key) == 0 {
		return errEmptyKey
	}
	if b.db == nil {
		return errClosedBatch
	}
	b.ops.Delete(key)
	return nil
}

func (b *batch) Write() error     { return b.commit(false) }
func (b *batch) WriteSync() error { return b.commit(true) }

func (b *batch) commit(durable bool) error {
	d := b.db
	if d == nil {
		return errClosedBatch
	}
	d.calls.RLock()
	defer d.calls.RUnlock()
	if err := d.db.Write(&b.ops, &opt.WriteOptions{Sync: durable}); err != nil {
		return err
	}
	return b.Close()
}

func (b *batch) Close() error {
	*b = batch{}
	return nil
}
