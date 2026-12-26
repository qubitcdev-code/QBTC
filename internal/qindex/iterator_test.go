package qindex

import (
	"bytes"
	"slices"
	"testing"

	dbm "github.com/cometbft/cometbft-db"
)

func TestIteratorParity(t *testing.T) {
	checkProviders(t, func(t *testing.T, d dbm.DB) {
		keys := []string{"\x00", "a", "a\x00", "a\xff", "b", "c", "\xff", "\xff\x00"}
		for i, k := range keys {
			indexOK(t, d.Set([]byte(k), []byte(k)))
			if i == 3 {
				// Exercise a range that crosses a table and the live memtable.
				indexOK(t, d.Compact(nil, nil))
			}
		}
		for _, bounds := range [][2][]byte{
			{nil, nil}, {nil, []byte("a")}, {[]byte("b"), nil},
			{[]byte("a"), []byte("b")}, {[]byte("a!"), []byte("bb")},
			{[]byte("b"), []byte("b")}, {[]byte("c"), []byte("a")},
			{[]byte{0xff}, nil}, {[]byte{0xff, 0xff}, nil},
		} {
			start, end := bounds[0], bounds[1]
			var want []string
			for _, k := range keys {
				if k >= string(start) && (end == nil || k < string(end)) {
					want = append(want, k)
				}
			}
			for _, scan := range []func([]byte, []byte) (dbm.Iterator, error){d.Iterator, d.ReverseIterator} {
				it, err := scan(start, end)
				indexOK(t, err)
				checkRange(t, it, start, end, want)
				slices.Reverse(want)
			}
		}
		for _, scan := range []func([]byte, []byte) (dbm.Iterator, error){d.Iterator, d.ReverseIterator} {
			for _, bounds := range [][2][]byte{{{}, nil}, {nil, {}}} {
				if it, err := scan(bounds[0], bounds[1]); it != nil || err == nil {
					t.Fatal("accepted a non-nil empty bound")
				}
			}
		}
		// A prefix containing only 0xff has no finite upper bound.
		prefix := dbm.NewPrefixDB(d, []byte{0xff})
		it, err := prefix.ReverseIterator(nil, nil)
		indexOK(t, err)
		defer it.Close()
		if !it.Valid() || !bytes.Equal(it.Key(), []byte{0}) {
			t.Fatal("lost the uppermost prefixed key")
		}
	})
}

func checkRange(t *testing.T, it dbm.Iterator, start, end []byte, want []string) {
	t.Helper()
	defer it.Close()
	lo, hi := it.Domain()
	if !bytes.Equal(lo, start) || !bytes.Equal(hi, end) {
		t.Fatalf("domain [%x,%x), want [%x,%x)", lo, hi, start, end)
	}
	var got []string
	for ; it.Valid(); it.Next() {
		if !bytes.Equal(it.Key(), it.Value()) {
			t.Fatal("wrong value for key", it.Key())
		}
		got = append(got, string(it.Key()))
	}
	indexOK(t, it.Error())
	if !slices.Equal(got, want) {
		t.Fatalf("range [%x,%x): got %q, want %q", start, end, got, want)
	}
	checkInvalidCursor(t, it)
	indexOK(t, it.Close())
	checkInvalidCursor(t, it)
}

func checkInvalidCursor(t *testing.T, it dbm.Iterator) {
	t.Helper()
	if it.Valid() {
		t.Fatal("invalid iterator became valid again")
	}
	for _, use := range []func(){it.Next, func() { it.Key() }, func() { it.Value() }} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("access to an invalid cursor did not panic")
				}
			}()
			use()
		}()
	}
}
