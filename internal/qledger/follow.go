package qledger

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"

	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

// ErrFollowCapacity marks a local resource limit independent of consensus.
var ErrFollowCapacity = errors.New("live index exceeds the snapshot coin limit")

// CoinChange reports a net change to the set of live coins in one block.
// A spent coin carries its previous value. An output created and consumed
// within the same block never enters the set.
type CoinChange struct {
	Point utxo.Outpoint
	Coin  Coin
	Spent bool
}

// Follower reexecutes a contiguous suffix in a disposable tree. The caller
// serializes access and enforces its own clock and persisted height floor.
type Follower struct {
	dir   string
	db    *bolt.DB
	doc   *types.GenesisDoc
	light *Light
	state State
	head  *types.SignedHeader
	coins int
}

// FollowSnapshot authenticates both the starting coin set and the private
// replay tree using a single reconstruction of the pinned file.
func FollowSnapshot(path string, manifest []byte, pin utxo.Hash) (*Follower, *Snapshot, error) {
	s, genesis, _, err := loadSnapshotFile(path, manifest, pin, true)
	if err != nil {
		return nil, nil, err
	}
	doc, err := EngineGenesis(manifest)
	if err != nil {
		return nil, nil, err
	}
	light, err := NewLight(manifest)
	if err != nil {
		return nil, nil, err
	}
	head, err := decodeSuccessor(s.certificate)
	if err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "qnr2-follow-*")
	if err != nil {
		return nil, nil, err
	}
	// Never reopen this scratch tree. Only the wallet's signed checkpoint
	// is durable. Every restart verifies the supplied snapshot again.
	db, err := bolt.Open(filepath.Join(dir, "tree.db"), 0600, &bolt.Options{NoSync: true})
	if err != nil {
		return nil, nil, errors.Join(err, os.RemoveAll(dir))
	}
	f := &Follower{dir: dir, db: db, doc: doc, light: light, state: s.base.state, head: head, coins: len(s.Coins)}
	if _, err := s.rebuild(db, genesis); err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	out := s.Snapshot
	return f, &out, nil
}

func (f *Follower) Close() error {
	if f == nil || f.db == nil {
		return nil
	}
	db := f.db
	f.db = nil
	return errors.Join(db.Close(), os.RemoveAll(f.dir))
}

func coinChanges(tx *bolt.Tx, edits map[string][]byte, count int) ([]CoinChange, int, error) {
	var changes []CoinChange
	for key, value := range edits {
		if key[0] != 'C' {
			continue
		}
		k := []byte(key)
		spent := value == nil
		if spent {
			before, err := qtree.Get(tx, k)
			if err != nil {
				return nil, 0, err
			}
			if before == nil {
				continue // A spend of an output created in this block.
			}
			value = before
			count--
		} else {
			count++
		}
		c, err := decodeCoin(value)
		if err != nil {
			return nil, 0, err
		}
		p := utxo.Outpoint{TxID: utxo.Hash(k[1:33]), Index: le.Uint32(k[33:])}
		changes = append(changes, CoinChange{p, c, spent})
	}
	if count < 0 || count > maxSnapshotCoins {
		return nil, 0, ErrFollowCapacity
	}
	return changes, count, nil
}

// Advance requires the exact block fixed by the previous signed header
// and a new signed successor committing to this block's execution.
func (f *Follower) Advance(ctx context.Context, block *types.Block, next *types.SignedHeader) ([]CoinChange, error) {
	if f == nil || f.db == nil {
		return nil, errStore
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h := f.head.Height
	if h == math.MaxInt64 || block == nil || block.Height != h || h != f.state.height+1 ||
		!bytes.Equal(f.state.block[:], f.head.LastBlockID.Hash) ||
		f.light.VerifyHeader(h+1, next) != nil || !next.LastBlockID.Equals(f.head.Commit.BlockID) ||
		!next.Time.After(f.head.Time) {
		return nil, errInvalid
	}
	// Keep no aliases into RPC data after a successful step.
	raw, err := next.ToProto().Marshal()
	if err != nil {
		return nil, err
	}
	signed, err := decodeSuccessor(raw)
	if err != nil {
		return nil, err
	}
	parent := blockParent{f.head.LastBlockID, f.state.at}
	b, err := verifyLinkedBlock(f.doc, &parent, block, f.head.Commit)
	if err != nil {
		return nil, err
	}
	if len(b.Transactions) > utxo.MaxBlockInputs ||
		!bytes.Equal(sm.TxResultsHash(response(utxo.Hash{}, len(b.Transactions)).TxResults), signed.LastResultsHash) {
		return nil, errInvalid
	}
	var state State
	var changes []CoinChange
	var count int
	err = f.db.Update(func(tx *bolt.Tx) error {
		old, err := qtree.Root(tx)
		if err != nil || !bytes.Equal(old[:], f.head.AppHash) {
			return errStore
		}
		candidate, edits, err := f.state.execute(tx, b)
		if err != nil {
			return err
		}
		state = candidate
		changes, count, err = coinChanges(tx, edits, f.coins)
		if err != nil {
			return err
		}
		root, err := qtree.Apply(tx, edits)
		if err != nil {
			return err
		}
		if !bytes.Equal(root[:], signed.AppHash) {
			return errInvalid
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	f.state, f.head, f.coins = state, signed, count
	return changes, nil
}
