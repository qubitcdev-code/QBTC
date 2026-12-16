package main

import (
	"context"
	"errors"
	"testing"

	db "github.com/cometbft/cometbft-db"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestRetainedPartKeys(t *testing.T) {
	mem := db.NewMemDB()
	defer mem.Close()
	for _, key := range []string{"H:1", "C:3", "P:17:0", "P:17:1", "P:81:4"} {
		must(t, mem.Set([]byte(key), []byte{1}))
	}
	must(t, checkPartKeys(mem, 17, 81))
	for _, key := range []string{"P:16:2", "P:82:0", "P:2:4", "P:32:", "P:032:0", "P:32:-1", "P:40:0:1"} {
		must(t, mem.Set([]byte(key), []byte{1}))
		if checkPartKeys(mem, 17, 81) == nil {
			t.Fatalf("accepted %q", key)
		}
		must(t, mem.Delete([]byte(key)))
	}
}

type heights []int64

func (h *heights) ABCIInfo(context.Context) (*ctypes.ResultABCIInfo, error) {
	if len(*h) == 0 {
		return nil, errors.New("offline")
	}
	height := (*h)[0]
	*h = (*h)[1:]
	if height == -2 {
		return nil, nil
	}
	r := new(ctypes.ResultABCIInfo)
	r.Response.LastBlockHeight = height
	r.Response.LastBlockAppHash = make([]byte, 32)
	return r, nil
}

func TestWaitForPublication(t *testing.T) {
	h := heights{3, 4, 5}
	must(t, waitForPublication(&h, 4, utxo.Hash{}))
	if len(h) != 1 {
		t.Fatal("did not wait for application commit")
	}
	// A later tip need not have the same application hash.
	must(t, waitForPublication(&h, 4, utxo.Hash{1}))
	for _, bad := range []heights{{4}, {-1}, {-2}, {}} {
		if waitForPublication(&bad, 4, utxo.Hash{1}) == nil {
			t.Fatal("accepted invalid publication")
		}
	}
}
