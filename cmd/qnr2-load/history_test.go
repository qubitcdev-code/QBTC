package main

import (
	"context"
	"errors"
	"testing"

	db "github.com/cometbft/cometbft-db"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestStoppedBlockHistory(t *testing.T) {
	for _, mode := range []string{"complete", "missing part", "wrong part root", "malformed part"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			// A single retained block spans two parts. Its metadata and
			// first part can both survive an incomplete write or restore.
			block := types.MakeBlock(1, []types.Tx{make(types.Tx, types.BlockPartSizeBytes)}, &types.Commit{}, nil)
			block.ProposerAddress = make([]byte, 20)
			block.ValidatorsHash = make([]byte, 32)
			parts, err := block.MakePartSet(types.BlockPartSizeBytes)
			must(t, err)
			if parts.Total() != 2 {
				t.Fatal("expected a two-part block")
			}
			meta := types.NewBlockMeta(block, parts)
			handle, err := db.NewGoLevelDB("blockstore", dir)
			must(t, err)
			blocks := store.NewBlockStore(handle)
			blocks.SaveBlock(block, parts, &types.Commit{Height: 1, BlockID: meta.BlockID})
			switch mode {
			case "missing part":
				must(t, handle.DeleteSync([]byte("P:1:1")))
			case "wrong part root":
				meta.BlockID.PartSetHeader.Hash[0] ^= 1
				raw, err := meta.ToProto().Marshal()
				must(t, err)
				must(t, handle.SetSync([]byte("H:1"), raw))
			case "malformed part":
				must(t, handle.SetSync([]byte("P:1:1"), []byte{0xff}))
			}
			must(t, blocks.Close())
			err = history(dir)
			if mode == "complete" {
				must(t, err)
			} else if err == nil {
				t.Fatal("accepted incomplete or inconsistent block history")
			}
		})
	}
}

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
