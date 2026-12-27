package qindex

import (
	"errors"
	"fmt"
	"sync"

	dbm "github.com/cometbft/cometbft-db"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"
	"github.com/syndtr/goleveldb/leveldb/util"
)

type ownedStorage interface {
	storage.Storage
	Release()
}

// The pinned CometBFT provider accepts options but cannot wrap an engine
// opened with custom storage. Keep the adapter at the dbm.DB boundary.
type database struct {
	db        *leveldb.DB
	storage   ownedStorage
	calls     sync.RWMutex
	closeOnce sync.Once
	closeErr  error
}

var (
	_           dbm.DB = (*database)(nil)
	errEmptyKey        = errors.New("key cannot be empty")
	errNilValue        = errors.New("value cannot be nil")
)

func validateEntry(key, value []byte) error {
	switch {
	case len(key) == 0:
		return errEmptyKey
	case value == nil:
		return errNilValue
	default:
		return nil
	}
}

func (d *database) Get(key []byte) ([]byte, error) {
	if len(key) == 0 {
		return nil, errEmptyKey
	}
	d.calls.RLock()
	defer d.calls.RUnlock()
	v, err := d.db.Get(key, nil)
	if err == leveldb.ErrNotFound {
		return nil, nil
	}
	return v, err
}

func (d *database) Has(key []byte) (bool, error) {
	v, err := d.Get(key)
	return v != nil, err
}

func (d *database) Set(key, value []byte) error     { return d.put(key, value, false) }
func (d *database) SetSync(key, value []byte) error { return d.put(key, value, true) }

func (d *database) put(key, value []byte, durable bool) error {
	if err := validateEntry(key, value); err != nil {
		return err
	}
	d.calls.RLock()
	defer d.calls.RUnlock()
	return d.db.Put(key, value, &opt.WriteOptions{Sync: durable})
}

func (d *database) Delete(key []byte) error     { return d.remove(key, false) }
func (d *database) DeleteSync(key []byte) error { return d.remove(key, true) }

func (d *database) remove(key []byte, durable bool) error {
	if len(key) == 0 {
		return errEmptyKey
	}
	d.calls.RLock()
	defer d.calls.RUnlock()
	return d.db.Delete(key, &opt.WriteOptions{Sync: durable})
}

func (d *database) Compact(start, end []byte) error {
	d.calls.RLock()
	defer d.calls.RUnlock()
	return d.db.CompactRange(util.Range{Start: start, Limit: end})
}

func (d *database) Stats() map[string]string {
	d.calls.RLock()
	defer d.calls.RUnlock()
	stats := make(map[string]string)
	for _, name := range []string{"stats", "sstables", "blockpool", "cachedblock", "openedtables", "alivesnaps", "aliveiters"} {
		key := "leveldb." + name
		if value, err := d.db.GetProperty(key); err == nil {
			stats[key] = value
		}
	}
	return stats
}

func (d *database) Print() error {
	d.calls.RLock()
	defer d.calls.RUnlock()
	report, err := d.db.GetProperty("leveldb.stats")
	if err != nil {
		return err
	}
	if _, err := fmt.Println(report); err != nil {
		return err
	}
	it := d.db.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		if _, err := fmt.Printf("[%X]:\t[%X]\n", it.Key(), it.Value()); err != nil {
			return err
		}
	}
	return it.Error()
}

// As with LevelDB, callers must release iterators before shutdown. Open
// leaves storage ownership with us, including the directory lock.
func (d *database) Close() error {
	d.closeOnce.Do(func() {
		// A write or range compaction can be waiting for a table writer.
		// Release it before draining calls. Closing the engine first can
		// race a compaction acknowledgement in GoLevelDB.
		d.storage.Release()
		d.calls.Lock()
		defer d.calls.Unlock()
		d.closeErr = errors.Join(d.db.Close(), d.storage.Close())
	})
	return d.closeErr
}
