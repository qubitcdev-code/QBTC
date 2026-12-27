package qindex

import (
	dbm "github.com/cometbft/cometbft-db"
	"github.com/syndtr/goleveldb/leveldb/iterator"
	"github.com/syndtr/goleveldb/leveldb/util"
)

type cursor struct {
	source  iterator.Iterator
	bounds  util.Range
	reverse bool
}

func (d *database) Iterator(start, end []byte) (dbm.Iterator, error) {
	return d.scan(start, end, false)
}

func (d *database) ReverseIterator(start, end []byte) (dbm.Iterator, error) {
	return d.scan(start, end, true)
}

func (d *database) scan(start, end []byte, reverse bool) (dbm.Iterator, error) {
	if start != nil && len(start) == 0 || end != nil && len(end) == 0 {
		return nil, errEmptyKey
	}
	// The engine enforces [Start, Limit) on both First and Last. CometBFT
	// expects a positioned iterator, including for an empty result.
	c := &cursor{bounds: util.Range{Start: start, Limit: end}, reverse: reverse}
	d.calls.RLock()
	defer d.calls.RUnlock()
	c.source = d.db.NewIterator(&c.bounds, nil)
	if reverse {
		c.source.Last()
	} else {
		c.source.First()
	}
	return c, nil
}

func (c *cursor) Domain() ([]byte, []byte) { return c.bounds.Start, c.bounds.Limit }
func (c *cursor) Valid() bool              { return c.source.Valid() && c.source.Error() == nil }
func (c *cursor) Error() error             { return c.source.Error() }
func (c *cursor) Key() []byte              { return c.current().Key() }
func (c *cursor) Value() []byte            { return c.current().Value() }

func (c *cursor) current() iterator.Iterator {
	if !c.Valid() {
		panic("iterator is invalid")
	}
	return c.source
}

func (c *cursor) Next() {
	if c.reverse {
		c.current().Prev()
	} else {
		c.current().Next()
	}
}

func (c *cursor) Close() error {
	c.source.Release()
	return nil
}
