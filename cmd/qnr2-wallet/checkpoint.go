package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
	bolt "go.etcd.io/bbolt"
)

var (
	checkpointBucket = []byte("qnr2-light-v1")
	checkpointKey    = []byte("signed")
	chainKey         = []byte("manifest")
	errCheckpoint    = errors.New("untrusted wallet checkpoint")
	errStale         = errors.New("stale or inconsistent execution height")
)

type wallet struct {
	peer        upstream
	index       *ownerIndex
	follow      *liveIndex
	network     utxo.Hash
	light       *qledger.Light
	db          *bolt.DB
	last        *types.SignedHeader
	ownerAnchor *types.SignedHeader
	busy        chan struct{}
	failed      bool
}

func openWallet(address, path, pin, dir string, init bool, source snapshotSource) (*wallet, error) {
	resume := source.resumeBlocks != 0
	if resume && (init || !source.follow || source.resumeBlocks < 1 || source.resumeBlocks > maxResumeBlocks) {
		return nil, errCheckpoint
	}
	peer, err := connect(address)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, errors.New("invalid manifest file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != pin {
		return nil, errors.New("manifest pin mismatch")
	}
	light, err := qledger.NewLight(raw)
	if err != nil {
		return nil, err
	}
	genesis, err := qledger.New(raw)
	if err != nil {
		return nil, err
	}
	idx, replay, err := source.load(raw)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Close the temporary tree on any failed startup.
		if replay != nil {
			replay.Close()
		}
	}()
	if init {
		if err := os.Mkdir(dir, 0700); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("expected private state directory")
	}
	file := filepath.Join(dir, "checkpoint.db")
	if !init {
		st, err := os.Lstat(file)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() == 0 {
			return nil, errCheckpoint
		}
	}
	db, err := bolt.Open(file, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	w := &wallet{peer: peer, network: genesis.NetworkID(), light: light, db: db, busy: make(chan struct{}, 1)}
	if init {
		err = db.Update(func(tx *bolt.Tx) error {
			b, e := tx.CreateBucket(checkpointBucket)
			if e != nil {
				return e
			}
			if e = b.Put(chainKey, sum[:]); e != nil {
				return e
			}
			return b.Put(checkpointKey, []byte{})
		})
		if err == nil {
			err = cometnode.SyncDirectory(dir)
		}
		if err == nil {
			err = cometnode.SyncDirectory(filepath.Dir(filepath.Clean(dir)))
		}
	} else {
		err = db.View(func(tx *bolt.Tx) error {
			b := tx.Bucket(checkpointBucket)
			if b == nil || !bytes.Equal(b.Get(chainKey), sum[:]) {
				return errCheckpoint
			}
			data := b.Get(checkpointKey)
			if data == nil {
				return errCheckpoint
			}
			var e error
			if len(data) != 0 {
				w.last, e = w.signedCheckpoint(data)
				if e != nil {
					return e
				}
			}
			// Resume must read both anchors together. Only ordinary
			// snapshot installation can advance the historical anchor.
			if idx == nil || resume {
				w.ownerAnchor, e = w.readOwnerAnchor(b)
			}
			return e
		})
	}
	if err == nil && idx != nil {
		if resume {
			err = w.matchSavedBase(idx)
		} else {
			err = w.installIndex(idx)
		}
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	if replay != nil {
		w.follow = newLiveIndex(idx, replay)
		replay = nil // Ownership transfers to the wallet.
	}
	return w, nil
}

func (w *wallet) Close() error {
	if w.follow != nil {
		return errors.Join(w.follow.replay.Close(), w.db.Close())
	}
	return w.db.Close()
}

func (w *wallet) signedCheckpoint(data []byte) (*types.SignedHeader, error) {
	var signed types.SignedHeader
	if len(data) > 1<<20 || cmtjson.Unmarshal(data, &signed) != nil || signed.Header == nil ||
		signed.Height < 2 || w.light.VerifyHeader(signed.Height, &signed) != nil {
		return nil, errCheckpoint
	}
	return &signed, nil
}

// Call only after authenticating the signed header and any requested proofs.
func fresh(prev, next *types.SignedHeader, minimum int64, now time.Time) error {
	if next == nil || next.Header == nil || next.Height < 2 || next.Height-1 < minimum ||
		next.Time.Before(now.Add(-time.Minute)) || next.Time.After(now.Add(5*time.Second)) {
		return errStale
	}
	if prev != nil && (next.Height < prev.Height || !consistent(prev, next)) {
		return errStale
	}
	return nil
}

// Compare independently authenticated checkpoints. A historical receipt
// can straddle the current checkpoint but must never contradict it.
func consistent(a, b *types.SignedHeader) bool {
	if a.Height == b.Height {
		return a.Commit.BlockID.Equals(b.Commit.BlockID)
	}
	if b.Height < a.Height {
		a, b = b, a
	}
	return b.Time.After(a.Time) && (b.Height != a.Height+1 || b.LastBlockID.Equals(a.Commit.BlockID))
}

// Fresh queries and historical receipts use the same consistency rules
// for both the immutable base and any verified in-process replay prefix.
func (w *wallet) consistentWithIndex(signed *types.SignedHeader) bool {
	return (w.ownerAnchor == nil || consistent(w.ownerAnchor, signed)) &&
		(w.follow == nil || (consistent(w.follow.head, signed) && consistent(w.follow.active.signed, signed)))
}

// A lock wait or storage flush can outlast the request or the signed
// checkpoint. Never roll back a committed height when a response expires.
func (w *wallet) checkReply(ctx context.Context, signed *types.SignedHeader, minimum int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fresh(w.last, signed, minimum, time.Now())
}

func (w *wallet) publishLatest(ctx context.Context, signed *types.SignedHeader, minimum int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := w.publish(signed, minimum); err != nil {
		return err
	}
	return w.checkReply(ctx, signed, minimum)
}

func (w *wallet) publish(signed *types.SignedHeader, minimum int64) error {
	if err := fresh(w.last, signed, minimum, time.Now()); err != nil {
		return err
	}
	// A verified private prefix is also a lower bound for new latest
	// queries, even if a later block interrupted the previous replay.
	if !w.consistentWithIndex(signed) || (w.follow != nil && signed.Height < w.follow.head.Height) {
		return errStale
	}
	if w.last != nil && w.last.Height == signed.Height {
		return nil
	}
	raw, err := cmtjson.Marshal(signed)
	if err != nil {
		return err
	}
	if err = w.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(checkpointBucket)
		if b == nil {
			return errCheckpoint
		}
		return b.Put(checkpointKey, raw)
	}); err != nil {
		// Do not keep serving from memory after uncertain persistence.
		w.failed = true
		return errCheckpoint
	}
	w.last = signed
	return nil
}
