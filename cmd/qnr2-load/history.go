package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	db "github.com/cometbft/cometbft-db"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// history inspects stopped rehearsal nodes. Never infer body retention from
// block metadata alone: CometBFT can retain old headers for evidence.
func history(dir string) (err error) {
	handle, err := db.NewGoLevelDBWithOpts("blockstore", dir, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	if err != nil {
		return err
	}
	defer handle.Close()
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("unreadable block store")
		}
	}()
	blocks := store.NewBlockStore(handle)
	base, tip := blocks.Base(), blocks.Height()
	if base < 1 || tip < base || tip > 100000 {
		return mismatch
	}
	hashes := make([]string, 0, tip-base+1)
	if err = checkPartKeys(handle, base, tip); err != nil {
		return err
	}
	for h := base; h <= tip; h++ {
		b := blocks.LoadBlock(h)
		if b == nil || b.Height != h || b.ValidateBasic() != nil {
			return fmt.Errorf("missing or malformed block at %d", h)
		}
		meta := blocks.LoadBlockMeta(h)
		parts, e := b.MakePartSet(types.BlockPartSizeBytes)
		if e != nil || meta == nil || !bytes.Equal(meta.BlockID.Hash, b.Hash()) || !parts.Header().Equals(meta.BlockID.PartSetHeader) {
			return mismatch
		}
		hashes = append(hashes, hex.EncodeToString(b.Hash()))
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"base": base, "tip": tip, "hashes": hashes})
}

// Include orphaned nonzero parts even when the engine has also pruned
// the associated metadata. This prefix is specific to CometBFT v0.40.1.
func checkPartKeys(handle db.DB, base, tip int64) error {
	iter, err := handle.Iterator([]byte("P:"), []byte("P;"))
	if err != nil {
		return err
	}
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		key := string(iter.Key())
		first, second, ok := strings.Cut(strings.TrimPrefix(key, "P:"), ":")
		h, e := strconv.ParseInt(first, 10, 64)
		i, e2 := strconv.ParseUint(second, 10, 32)
		if !ok || e != nil || e2 != nil || h < base || h > tip || fmt.Sprintf("P:%d:%d", h, i) != key {
			return fmt.Errorf("unexpected block part outside retained history")
		}
	}
	return iter.Error()
}
