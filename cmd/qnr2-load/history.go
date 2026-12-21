package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"strconv"
	"strings"

	db "github.com/cometbft/cometbft-db"
	"github.com/cometbft/cometbft/libs/pubsub/query"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/state/txindex/kv"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// history inspects stopped rehearsal nodes. Never infer body retention from
// block metadata alone: CometBFT can retain old headers for evidence.
func history(dir string, observer bool, out io.Writer) (err error) {
	options := &opt.Options{ReadOnly: true, ErrorIfMissing: true}
	handle, err := db.NewGoLevelDBWithOpts("blockstore", dir, options)
	if err != nil {
		return err
	}
	defer handle.Close()
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("unreadable history store")
		}
	}()
	blocks := store.NewBlockStore(handle)
	base, tip := blocks.Base(), blocks.Height()
	if base < 1 || tip < base || tip > 100000 {
		return mismatch
	}
	var index *kv.TxIndex
	if observer {
		if base != 1 {
			return mismatch
		}
		txDB, err := db.NewGoLevelDBWithOpts("tx_index", dir, options)
		if err != nil {
			return err
		}
		defer txDB.Close()
		index = kv.NewTxIndex(txDB)
	}
	digest := sha256.New()
	count := 0
	hashes := make([]string, 0, tip-base+1)
	headers := make([]types.PartSetHeader, 0, tip-base+1)
	for h := base; h <= tip; h++ {
		b := blocks.LoadBlock(h)
		if b == nil || b.Height != h || b.ValidateBasic() != nil {
			return fmt.Errorf("missing or malformed block at %d", h)
		}
		meta := blocks.LoadBlockMeta(h)
		parts, e := b.MakePartSet(types.BlockPartSizeBytes)
		// LoadBlockMeta trusts the stored protobuf. Bind the RPC header,
		// counts and reverse lookup to the block reconstructed from parts.
		if e != nil || meta == nil || meta.ValidateBasic() != nil || meta.Header.Height != h ||
			meta.NumTxs != len(b.Txs) || meta.BlockSize != b.Size() ||
			!bytes.Equal(meta.BlockID.Hash, b.Hash()) || !parts.Header().Equals(meta.BlockID.PartSetHeader) {
			return mismatch
		}
		if observer {
			byHash := blocks.LoadBlockMetaByHash(b.Hash())
			if byHash == nil || byHash.Header.Height != h || !byHash.BlockID.Equals(meta.BlockID) {
				return fmt.Errorf("observer block hash lookup at height %d: %w", h, mismatch)
			}
			if err := checkIndexedBlock(index, b, digest); err != nil {
				return fmt.Errorf("observer index at height %d: %w", h, err)
			}
			count += len(b.Txs)
		}
		hashes = append(hashes, hex.EncodeToString(b.Hash()))
		headers = append(headers, meta.BlockID.PartSetHeader)
	}
	if err = checkPartKeys(handle, base, headers); err != nil {
		return err
	}
	report := map[string]any{"base": base, "tip": tip, "hashes": hashes}
	if observer {
		report["tx_search"] = map[string]any{"count": count, "sha256": hex.EncodeToString(digest.Sum(nil))}
	}
	return json.NewEncoder(out).Encode(report)
}

// Limit each height search to a single block's results. Search returns
// unordered matches. Also check direct hash lookup for each original body.
func checkIndexedBlock(index *kv.TxIndex, b *types.Block, digest hash.Hash) error {
	q, err := query.New("tx.height = " + strconv.FormatInt(b.Height, 10))
	if err != nil {
		return err
	}
	found, err := index.Search(context.Background(), q)
	if err != nil {
		return err
	}
	if len(found) != len(b.Txs) {
		return mismatch
	}
	seen := make([]bool, len(found))
	// A QNR2 success is an empty ExecTxResult. Nonzero gas, events or
	// data would make an indexed receipt unusable by the light wallet.
	for _, tx := range found {
		if tx == nil || tx.Height != b.Height || tx.Result.Size() != 0 || uint64(tx.Index) >= uint64(len(seen)) ||
			seen[tx.Index] || !bytes.Equal(tx.Tx, b.Txs[tx.Index]) {
			return mismatch
		}
		seen[tx.Index] = true
	}
	// Fixed-width big-endian height and position followed by the SHA-256
	// transaction ID in block order. Empty blocks leave the digest unchanged.
	var position [12]byte
	binary.BigEndian.PutUint64(position[:8], uint64(b.Height))
	for i, body := range b.Txs {
		id := body.Hash()
		tx, err := index.Get(id)
		if err != nil {
			return err
		}
		if tx == nil || tx.Height != b.Height || int(tx.Index) != i || tx.Result.Size() != 0 || !bytes.Equal(tx.Tx, body) {
			return mismatch
		}
		binary.BigEndian.PutUint32(position[8:], tx.Index)
		digest.Write(position[:])
		digest.Write(id)
	}
	return nil
}

// LoadBlock reassembles the bytes without checking the stored proofs
// used by peers. Inspect those proofs and orphaned parts in the same
// pass. The P: prefix is specific to CometBFT v0.40.1.
func checkPartKeys(handle db.DB, base int64, headers []types.PartSetHeader) error {
	iter, err := handle.Iterator([]byte("P:"), []byte("P;"))
	if err != nil {
		return err
	}
	defer iter.Close()
	var missing uint64
	for _, header := range headers {
		missing += uint64(header.Total)
	}
	for ; iter.Valid(); iter.Next() {
		key := string(iter.Key())
		first, second, ok := strings.Cut(strings.TrimPrefix(key, "P:"), ":")
		h, e := strconv.ParseInt(first, 10, 64)
		i, e2 := strconv.ParseUint(second, 10, 32)
		if !ok || e != nil || e2 != nil || h < base || h-base >= int64(len(headers)) || fmt.Sprintf("P:%d:%d", h, i) != key {
			return fmt.Errorf("unexpected block part outside retained history")
		}
		header := headers[h-base]
		var pb cmtproto.Part
		if i >= uint64(header.Total) || pb.Unmarshal(iter.Value()) != nil {
			return fmt.Errorf("unexpected block part at %s", key)
		}
		part, err := types.PartFromProto(&pb)
		if err != nil || uint64(part.Index) != i || part.Proof.Total != int64(header.Total) ||
			part.Proof.Verify(header.Hash, part.Bytes) != nil {
			return fmt.Errorf("invalid stored block part proof at %s", key)
		}
		missing--
	}
	if err := iter.Error(); err != nil {
		return err
	}
	if missing != 0 {
		return fmt.Errorf("missing %d retained block parts", missing)
	}
	return nil
}
