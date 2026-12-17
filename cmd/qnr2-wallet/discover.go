package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
	bolt "go.etcd.io/bbolt"
)

var (
	ownerCheckpointKey = []byte("owner-snapshot-v1")
	ownerDigestKey     = []byte("owner-snapshot-sha256-v1")
	errIndex           = errors.New("verified owner snapshot unavailable")
)

type snapshotSource struct {
	path string
	pin  string
}

type ownedCoin struct {
	point utxo.Outpoint
	value utxo.Amount
	first int64
}

type ownerBalance struct {
	total   utxo.Amount
	outputs []ownedCoin
}

type ownerIndex struct {
	signed *types.SignedHeader
	pin    utxo.Hash
	owners map[utxo.Hash]*ownerBalance
}

type ownerPage struct {
	checkpoint
	Historical     bool         `json:"historical"`
	SnapshotSHA256 string       `json:"snapshot_sha256"`
	Owner          string       `json:"owner"`
	TotalAtoms     string       `json:"total_atoms"`
	TotalQBTC      string       `json:"total_qbtc"`
	TotalOutputs   int          `json:"total_outputs"`
	Offset         int          `json:"offset"`
	Coins          []coinResult `json:"coins"`
	NextCursor     string       `json:"next_cursor,omitempty"`
}

func (s snapshotSource) load(manifest []byte) (*ownerIndex, error) {
	if s.path == "" && s.pin == "" {
		return nil, nil
	}
	pin, err := parseHash(s.pin)
	if s.path == "" || err != nil {
		return nil, errors.New("expected --snapshot and a lowercase --snapshot-pin")
	}
	state, err := qledger.ReadSnapshot(s.path, manifest, pin)
	if err != nil {
		return nil, err
	}
	return buildOwnerIndex(state, pin)
}

// Only the authenticated snapshot reader supplies this map. It checks all
// records and reconstructs the root before an owner with no outputs can be
// distinguished from an incomplete read.
func buildOwnerIndex(state *qledger.Snapshot, pin utxo.Hash) (*ownerIndex, error) {
	if state == nil || state.Successor == nil || state.Successor.Header == nil || state.Successor.Height < 2 || state.Coins == nil {
		return nil, errIndex
	}
	idx := &ownerIndex{signed: state.Successor, pin: pin, owners: make(map[utxo.Hash]*ownerBalance)}
	for point, coin := range state.Coins {
		if point.Index >= utxo.MaxOutputs || coin.First < 1 || coin.Value.IsZero() {
			return nil, errIndex
		}
		balance := idx.owners[coin.Owner]
		if balance == nil {
			balance = &ownerBalance{}
			idx.owners[coin.Owner] = balance
		}
		total, err := balance.total.Add(coin.Value)
		if err != nil {
			return nil, err
		}
		balance.total = total
		balance.outputs = append(balance.outputs, ownedCoin{point, coin.Value, coin.First})
	}
	for _, balance := range idx.owners {
		slices.SortFunc(balance.outputs, func(a, b ownedCoin) int {
			if c := bytes.Compare(a.point.TxID[:], b.point.TxID[:]); c != 0 {
				return c
			}
			return cmp.Compare(a.point.Index, b.point.Index)
		})
	}
	return idx, nil
}

// Older light wallets have neither entry. After discovery has been enabled
// the two entries must agree, even when the snapshot file is unavailable.
func (w *wallet) readOwnerAnchor(b *bolt.Bucket) (*types.SignedHeader, error) {
	data, expected := b.Get(ownerCheckpointKey), b.Get(ownerDigestKey)
	if data == nil && expected == nil {
		return nil, nil
	}
	if len(data) == 0 || len(data) > 1<<20 || len(expected) != sha256.Size {
		return nil, errCheckpoint
	}
	sum := sha256.Sum256(data)
	if !bytes.Equal(sum[:], expected) {
		return nil, errCheckpoint
	}
	signed, err := w.signedCheckpoint(data)
	if err != nil || (w.last != nil && !consistent(w.last, signed)) {
		return nil, errCheckpoint
	}
	return signed, nil
}

// Protect the snapshot history independently of the live checkpoint. A
// historical query never calls publish or fetches state from the observer.
func (w *wallet) installIndex(idx *ownerIndex) error {
	next := idx.signed
	if w.light.VerifyHeader(next.Height, next) != nil || next.Time.After(time.Now().Add(5*time.Second)) ||
		(w.last != nil && !consistent(w.last, next)) {
		return errStale
	}
	raw, err := cmtjson.Marshal(next)
	if err != nil {
		return err
	}
	err = w.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(checkpointBucket)
		if b == nil {
			return errCheckpoint
		}
		prev, err := w.readOwnerAnchor(b)
		if err != nil {
			return err
		}
		if prev != nil {
			if next.Height < prev.Height || !consistent(prev, next) {
				return errStale
			}
			if next.Height == prev.Height {
				return nil
			}
		}
		if err := b.Put(ownerCheckpointKey, raw); err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		return b.Put(ownerDigestKey, sum[:])
	})
	if err != nil {
		return err
	}
	w.index, w.ownerAnchor = idx, next
	return nil
}

// The cursor contains a page boundary plus a deterministic binding to this
// exact snapshot and owner. The binding is public and grants no authority.
func (idx *ownerIndex) cursor(owner utxo.Hash, offset int) string {
	pos := binary.BigEndian.AppendUint64(nil, uint64(offset))
	h := sha256.New()
	h.Write([]byte("QBTC/QNR2/owner-page/v1\x00"))
	h.Write([]byte(idx.signed.ChainID))
	h.Write(idx.pin[:])
	h.Write(owner[:])
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(idx.signed.Height-1)))
	h.Write(idx.signed.Commit.BlockID.Hash)
	h.Write(idx.signed.AppHash)
	h.Write(pos)
	return hex.EncodeToString(h.Sum(pos))
}

func (idx *ownerIndex) discover(req request, minimum int64) (ownerPage, error) {
	owner, err := parseHash(req.Owner)
	if err != nil {
		return ownerPage{}, errRequest
	}
	if idx == nil {
		return ownerPage{}, errIndex
	}
	if idx.signed.Height-1 < minimum {
		return ownerPage{}, errStale
	}
	balance := idx.owners[owner]
	if balance == nil {
		balance = &ownerBalance{}
	}
	n := len(balance.outputs)
	start := 0
	if req.Cursor != "" {
		if len(req.Cursor) != 2*(8+sha256.Size) {
			return ownerPage{}, errRequest
		}
		pos, err := strconv.ParseUint(req.Cursor[:16], 16, 64)
		if err != nil || pos == 0 || pos >= uint64(n) || pos%qledger.MaxQueryPoints != 0 || idx.cursor(owner, int(pos)) != req.Cursor {
			return ownerPage{}, errRequest
		}
		start = int(pos)
	}
	end := min(n, start+qledger.MaxQueryPoints)
	out := ownerPage{
		checkpoint: checkpointOf(idx.signed), Historical: true, SnapshotSHA256: hex.EncodeToString(idx.pin[:]),
		Owner: req.Owner, TotalAtoms: balance.total.String(), TotalQBTC: balance.total.QBTCString(),
		Offset: start, TotalOutputs: n, Coins: make([]coinResult, 0, end-start),
	}
	for _, coin := range balance.outputs[start:end] {
		name := hex.EncodeToString(coin.point.TxID[:]) + ":" + strconv.FormatUint(uint64(coin.point.Index), 10)
		out.Coins = append(out.Coins, coinResult{
			Point: name, Present: true, Owner: req.Owner, Atoms: coin.value.String(), QBTC: coin.value.QBTCString(), First: strconv.FormatInt(coin.first, 10),
		})
	}
	if end < n {
		out.NextCursor = idx.cursor(owner, end)
	}
	return out, nil
}
