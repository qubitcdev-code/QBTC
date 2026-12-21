package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	db "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/state/txindex/kv"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestStoppedBlockHistory(t *testing.T) {
	for _, mode := range []string{"complete", "missing part", "wrong part root", "malformed part", "header", "count", "size",
		"proof leaf", "proof aunt", "proof total", "extra part"} {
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
			case "wrong part root", "header", "count", "size":
				switch mode {
				case "wrong part root":
					meta.BlockID.PartSetHeader.Hash[0] ^= 1
				case "header":
					meta.Header.ChainID = "other"
				case "count":
					meta.NumTxs++
				case "size":
					meta.BlockSize++
				}
				raw, err := meta.ToProto().Marshal()
				must(t, err)
				must(t, handle.SetSync([]byte("H:1"), raw))
			case "malformed part":
				must(t, handle.SetSync([]byte("P:1:1"), []byte{0xff}))
			case "proof leaf", "proof aunt", "proof total", "extra part":
				part, err := parts.GetPart(1).ToProto()
				must(t, err)
				key := "P:1:1"
				switch mode {
				case "proof leaf":
					part.Proof.LeafHash[0] ^= 1
				case "proof aunt":
					part.Proof.Aunts[0][0] ^= 1
				case "proof total":
					part.Proof.Total++
				case "extra part":
					key = "P:1:2"
				}
				raw, err := part.Marshal()
				must(t, err)
				must(t, handle.SetSync([]byte(key), raw))
			}
			must(t, blocks.Close())
			err = history(dir, false, io.Discard)
			if mode == "complete" {
				must(t, err)
			} else if err == nil {
				t.Fatal("accepted incomplete or inconsistent block history")
			}
		})
	}
}

func TestObserverHistory(t *testing.T) {
	dir := t.TempDir()
	block := types.MakeBlock(1, []types.Tx{[]byte("alpha"), []byte("beta")}, &types.Commit{}, nil)
	block.ProposerAddress = make([]byte, 20)
	block.ValidatorsHash = make([]byte, 32)
	parts, err := block.MakePartSet(types.BlockPartSizeBytes)
	must(t, err)
	handle, err := db.NewGoLevelDB("blockstore", dir)
	must(t, err)
	blocks := store.NewBlockStore(handle)
	blocks.SaveBlock(block, parts, &types.Commit{Height: 1, BlockID: types.NewBlockMeta(block, parts).BlockID})
	must(t, blocks.Close())

	var out bytes.Buffer
	must(t, history(dir, false, &out))
	if bytes.Contains(out.Bytes(), []byte("tx_search")) || history(dir, true, io.Discard) == nil {
		t.Fatal("wrong history mode or missing index accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "tx_index.db")); !os.IsNotExist(err) {
		t.Fatal("observer inspection created a missing index")
	}
	handle, err = db.NewGoLevelDB("tx_index", dir)
	must(t, err)
	index := kv.NewTxIndex(handle)
	for i, body := range block.Txs {
		must(t, index.Index(&abci.TxResult{Height: 1, Index: uint32(i), Tx: body}))
	}
	must(t, handle.Close())
	out.Reset()
	must(t, history(dir, true, &out))
	var report struct {
		Base, Tip int64
		Hashes    []string
		Search    struct {
			Count  int
			SHA256 string
		} `json:"tx_search"`
	}
	must(t, json.Unmarshal(out.Bytes(), &report))
	if report.Base != 1 || report.Tip != 1 || len(report.Hashes) != 1 || report.Search.Count != 2 ||
		report.Search.SHA256 != "4f4b29c49ab18e181d9eba598f6ea11cb4002c083657938e7c247d68ac71649e" {
		t.Fatalf("unexpected observer evidence %s", out.Bytes())
	}
	if run([]string{"observer-history", dir, "extra"}) == nil {
		t.Fatal("accepted extra history arguments")
	}
	handle, err = db.NewGoLevelDB("blockstore", dir)
	must(t, err)
	// The store formats raw bytes in lowercase. HexBytes implements
	// fmt.Formatter and prints uppercase even with the %x verb.
	key := []byte(fmt.Sprintf("BH:%x", []byte(block.Hash())))
	height, err := handle.Get(key)
	must(t, err)
	if string(height) != "1" {
		t.Fatal("missing block hash fixture")
	}
	must(t, handle.DeleteSync(key))
	must(t, handle.Close())
	must(t, history(dir, false, io.Discard))
	if history(dir, true, io.Discard) == nil {
		t.Fatal("accepted an observer with a missing block hash lookup")
	}
}

func TestObserverSearchDigestAcrossEmptyBlocks(t *testing.T) {
	handle := db.NewMemDB()
	defer handle.Close()
	index := kv.NewTxIndex(handle)
	digest := sha256.New()
	// Two transfers, an empty block, a transfer and a cold restart
	// with no additional payments. Keep the same vector in Python.
	for n, txs := range [][]types.Tx{{[]byte("alpha"), []byte("beta")}, nil, {[]byte("gamma")}, nil} {
		h := int64(n + 1)
		for i, tx := range txs {
			must(t, index.Index(&abci.TxResult{Height: h, Index: uint32(i), Tx: tx}))
		}
		must(t, checkIndexedBlock(index, types.MakeBlock(h, txs, &types.Commit{}, nil), digest))
		if h >= 3 && fmt.Sprintf("%x", digest.Sum(nil)) != "a47622c7d1208570c20f6dc245abad829200f3a9a8cce0adabce302581fca16a" {
			t.Fatal("observer transaction digest changed")
		}
	}
}

func TestObserverIndexRequiresSearchAndHashLookup(t *testing.T) {
	block := types.MakeBlock(7, []types.Tx{[]byte("alpha"), []byte("beta")}, &types.Commit{}, nil)
	for _, mode := range []string{"ok", "missing", "extra", "height", "position", "code", "gas", "data", "event", "body", "swapped keys", "missing search"} {
		t.Run(mode, func(t *testing.T) {
			handle := db.NewMemDB()
			defer handle.Close()
			index := kv.NewTxIndex(handle)
			for i, body := range block.Txs {
				tx := &abci.TxResult{Height: 7, Index: uint32(i), Tx: body}
				if i == 1 {
					switch mode {
					case "missing":
						continue
					case "extra":
						must(t, index.Index(&abci.TxResult{Height: 7, Index: 2, Tx: []byte("other")}))
					case "height":
						tx.Height++
					case "position":
						tx.Index++
					case "code":
						tx.Result.Code = 1
					case "gas":
						tx.Result.GasUsed = 1
					case "data":
						tx.Result.Data = []byte("extra")
					case "event":
						tx.Result.Events = []abci.Event{{Type: "extra"}}
					case "body":
						tx.Tx = []byte("changed")
					}
				}
				must(t, index.Index(tx))
			}
			switch mode {
			case "swapped keys":
				a, b := block.Txs[0].Hash(), block.Txs[1].Hash()
				x, err := handle.Get(a)
				must(t, err)
				y, err := handle.Get(b)
				must(t, err)
				must(t, handle.Set(a, y))
				must(t, handle.Set(b, x))
			case "missing search":
				it, err := db.IteratePrefix(handle, []byte("tx.height/"))
				must(t, err)
				key := bytes.Clone(it.Key())
				must(t, it.Close())
				must(t, handle.Delete(key))
			}
			if err := checkIndexedBlock(index, block, sha256.New()); (err == nil) != (mode == "ok") {
				t.Fatalf("wrong index verdict %v", err)
			}
		})
	}
}

func TestRetainedPartKeys(t *testing.T) {
	mem := db.NewMemDB()
	defer mem.Close()
	parts := types.NewPartSetFromData([]byte("fixture"), types.BlockPartSizeBytes)
	pb, err := parts.GetPart(0).ToProto()
	must(t, err)
	raw, err := pb.Marshal()
	must(t, err)
	headers := make([]types.PartSetHeader, 65)
	for i := range headers {
		headers[i] = parts.Header()
		must(t, mem.Set([]byte(fmt.Sprintf("P:%d:0", i+17)), raw))
	}
	must(t, mem.Set([]byte("H:1"), []byte{1}))
	must(t, mem.Set([]byte("C:3"), []byte{1}))
	must(t, checkPartKeys(mem, 17, headers))
	for _, key := range []string{"P:16:2", "P:82:0", "P:2:4", "P:32:", "P:032:0", "P:32:-1", "P:40:0:1", "P:17:1"} {
		must(t, mem.Set([]byte(key), raw))
		if checkPartKeys(mem, 17, headers) == nil {
			t.Fatalf("accepted %q", key)
		}
		must(t, mem.Delete([]byte(key)))
	}
	must(t, mem.Delete([]byte("P:18:0")))
	if checkPartKeys(mem, 17, headers) == nil {
		t.Fatal("accepted missing retained part")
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
