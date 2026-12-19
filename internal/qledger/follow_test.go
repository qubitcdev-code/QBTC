package qledger

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

func TestFollowerSignedSuffix(t *testing.T) {
	f := makeWallet(t)
	base := f.signed(t, f.current, types.BlockIDFlagAbsent)
	path := filepath.Join(t.TempDir(), "start.snap")
	pin, err := f.app.ExportSnapshot(path, base)
	appMust(t, err)
	manifest := ledgerManifest(t)
	wrong := bytes.Clone(manifest)
	wrong[4] ^= 1
	for _, tc := range []struct {
		m []byte
		p utxo.Hash
	}{{wrong, pin}, {manifest, utxo.Hash{1}}} {
		if client, _, err := FollowSnapshot(path, tc.m, tc.p); err == nil {
			client.Close()
			t.Fatal("accepted the wrong network or file pin")
		}
	}
	client, snapshot, err := FollowSnapshot(path, manifest, pin)
	appMust(t, err)
	defer client.Close()
	if snapshot.Successor.Height != 2 || snapshot.Coins[f.points[0]].Value != utxo.AmountFromUint64(100) {
		t.Fatal("wrong base")
	}
	// The caller does not own the private replay state.
	snapshot.Successor.LastBlockID.Hash[0] ^= 1
	clear(snapshot.Coins)
	next := f.signed(t, f.successor, types.BlockIDFlagCommit)
	reject := func(ctx context.Context, b *types.Block, n *types.SignedHeader) {
		t.Helper()
		if delta, err := client.Advance(ctx, b, n); err == nil || delta != nil || client.head.Height != 2 || client.state.Height() != 1 {
			t.Fatal("advanced on invalid input")
		}
		appMust(t, client.db.View(func(tx *bolt.Tx) error {
			root, err := qtree.Audit(tx)
			if err != nil || !bytes.Equal(root[:], base.AppHash) {
				t.Fatal("rejected step modified scratch")
			}
			return nil
		}))
	}
	ctx := t.Context()
	aborted, cancel := context.WithCancel(ctx)
	cancel()
	reject(aborted, f.current, next)
	reject(ctx, nil, next)
	reject(ctx, f.successor, next)
	reject(ctx, f.current, nil)
	reject(ctx, f.current, base)
	bad := f.signed(t, f.successor, types.BlockIDFlagAbsent)
	bad.Commit.Signatures[1] = types.NewCommitSigAbsent()
	reject(ctx, f.current, bad)
	f.current.Txs[0][0] ^= 1
	reject(ctx, f.current, next)
	f.current.Txs[0][0] ^= 1
	for _, change := range []func(*types.Header){
		func(h *types.Header) { h.AppHash = make([]byte, 32) },
		func(h *types.Header) { h.LastResultsHash = sm.TxResultsHash(nil) },
		func(h *types.Header) { h.LastBlockID.PartSetHeader.Total++ },
		func(h *types.Header) { h.Time = f.current.Time },
	} {
		other := f.altered(t, change)
		appMust(t, f.light.VerifyHeader(3, other))
		reject(ctx, f.current, other)
	}
	delta, err := client.Advance(ctx, f.current, next)
	appMust(t, err)
	if len(delta) != 2 {
		t.Fatal("expected only the original input and final output", delta)
	}
	for _, d := range delta {
		if d.Spent {
			if d.Point != f.points[0] || d.Coin.Value != utxo.AmountFromUint64(100) {
				t.Fatal("wrong spend", d)
			}
		} else if d.Point != f.points[2] || d.Coin.Value != utxo.AmountFromUint64(84) || d.Coin.First != 2 {
			t.Fatal("wrong final output", d)
		}
	}
	state, root := f.app.Store().Tip()
	if !bytes.Equal(client.state.header(), state.header()) || !bytes.Equal(client.head.AppHash, root[:]) {
		t.Fatal("replay differed from full application")
	}
	// Changing the caller's copy cannot change the certificate in memory.
	next.Commit.BlockID.Hash[0] ^= 1
	if bytes.Equal(next.Commit.BlockID.Hash, client.head.Commit.BlockID.Hash) {
		t.Fatal("retained caller's commit bytes")
	}
	if _, err = client.Advance(ctx, f.current, base); err == nil {
		t.Fatal("replayed a duplicate height")
	}
	dir := client.dir
	appMust(t, client.Close())
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("scratch directory left behind")
	}
	if _, err = client.Advance(ctx, f.current, base); err == nil {
		t.Fatal("advanced a closed follower")
	}
}

// Even a quorum-signed decision cannot substitute for checking individual
// transfer authorizations when constructing the live owner index.
func TestFollowerChecksTransactionAuthorization(t *testing.T) {
	f := makeWallet(t)
	st, _ := f.app.Store().Tip()
	p := f.points[2]
	c, err := f.app.Store().Lookup(p)
	appMust(t, err)
	raw, _ := signLedger(t, st, p, c, 1)
	raw[len(raw)-1] ^= 1
	b := snapshotNext(t, f.app, f.current, raw)
	signed := f.signed(t, b, types.BlockIDFlagCommit)
	file := filepath.Join(t.TempDir(), "base.snap")
	pin, err := f.app.ExportSnapshot(file, signed)
	appMust(t, err)
	client, _, err := FollowSnapshot(file, ledgerManifest(t), pin)
	appMust(t, err)
	defer client.Close()
	next := f.altered(t, func(h *types.Header) {
		h.Height = 4
		h.Time = b.Time.Add(time.Second)
		h.LastBlockID = signed.Commit.BlockID
		h.LastResultsHash = sm.TxResultsHash(response(utxo.Hash{}, 1).TxResults)
	})
	appMust(t, f.light.VerifyHeader(4, next))
	if changes, err := client.Advance(t.Context(), b, next); !errors.Is(err, utxo.ErrAuthorization) || changes != nil || client.state.height != 2 {
		t.Fatal("expected transaction verification before publication", err)
	}
}

func TestFollowerRejectsCorruptScratch(t *testing.T) {
	f, path, pin := snapshotFixture(t)
	client, _, err := FollowSnapshot(path, ledgerManifest(t), pin)
	appMust(t, err)
	defer client.Close()
	ctx := t.Context()
	_, err = f.app.FinalizeBlock(ctx, signedRequest(t, f.app, f.successor))
	appMust(t, err)
	_, err = f.app.Commit(ctx, nil)
	appMust(t, err)
	next := snapshotNext(t, f.app, f.successor)
	appMust(t, client.db.Update(func(tx *bolt.Tx) error {
		_, err := qtree.Apply(tx, map[string][]byte{"H": []byte("invalid")})
		return err
	}))
	if changes, err := client.Advance(ctx, f.successor, f.signed(t, next, types.BlockIDFlagCommit)); !errors.Is(err, errStore) || changes != nil {
		t.Fatal("accepted damaged tree", err)
	}
}

func TestFollowerCoinLimitRollback(t *testing.T) {
	f := makeWallet(t)
	state, _ := f.app.Store().Tip()
	_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	claim, err := qclaims.Sign(sk, state.network, 0, utxo.Amount{}, utxo.AmountFromUint64(10))
	appMust(t, err)
	block := snapshotNext(t, f.app, f.current, claim)
	base := f.signed(t, block, types.BlockIDFlagCommit)
	path := filepath.Join(t.TempDir(), "coin-limit.snap")
	pin, err := f.app.ExportSnapshot(path, base)
	appMust(t, err)
	client, _, err := FollowSnapshot(path, ledgerManifest(t), pin)
	appMust(t, err)
	defer client.Close()
	_, err = f.app.FinalizeBlock(t.Context(), signedRequest(t, f.app, block))
	appMust(t, err)
	_, err = f.app.Commit(t.Context(), nil)
	appMust(t, err)
	next := f.signed(t, snapshotNext(t, f.app, block), types.BlockIDFlagCommit)
	// Override the resource counter only. The signed tree and supplied
	// claim are real and the exact same step must succeed after rollback.
	client.coins = maxSnapshotCoins
	changes, err := client.Advance(t.Context(), block, next)
	if !errors.Is(err, ErrFollowCapacity) || changes != nil || client.coins != maxSnapshotCoins ||
		client.head.Height != 3 || client.state.height != 2 {
		t.Fatal("advanced past the live coin cap", err)
	}
	appMust(t, client.db.View(func(tx *bolt.Tx) error {
		root, err := qtree.Audit(tx)
		if err != nil || !bytes.Equal(root[:], base.AppHash) {
			t.Fatal("over-limit claim modified replay state", err)
		}
		return nil
	}))
	client.coins = maxSnapshotCoins - 1
	changes, err = client.Advance(t.Context(), block, next)
	appMust(t, err)
	if len(changes) != 1 || changes[0].Spent || changes[0].Coin.First != 4 || client.coins != maxSnapshotCoins {
		t.Fatal("incorrect coin change at the live coin cap")
	}
}
