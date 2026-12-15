package nativelab

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"

	db "github.com/cometbft/cometbft-db"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/mempool"
	"github.com/cometbft/cometbft/proxy"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

// Exercise the actual block executor with signed test commits, in-memory
// consensus databases and an on-disk application. No peers or listeners.
func TestSignedExecutor(t *testing.T) {
	v, _ := fixture(t)
	path := filepath.Join(t.TempDir(), "application")
	a := application(t, path)
	_, init := profile(t)
	first, err := a.InitChain(t.Context(), init)
	must(t, err)
	chain, err := sm.MakeGenesisState(a.doc)
	must(t, err)
	chain.Version.Consensus.App = AppVersion
	chain.AppHash = first.AppHash
	chain.LastResultsHash = sm.TxResultsHash(nil)
	verifier := finality.Verifier{ChainID: chain.ChainID, AppVersion: AppVersion, Validators: chain.Validators.Copy()}
	history := sm.NewStore(db.NewMemDB(), sm.StoreOptions{})
	defer history.Close()
	must(t, history.Save(chain))
	blocks := store.NewBlockStore(db.NewMemDB())
	defer blocks.Close()
	prev := &types.Commit{}
	for h := int64(1); h <= 4; h++ {
		b, parts, signed := signedFixtureBlock(t, chain, prev)
		id := signed.BlockID
		must(t, verifier.VerifyBlock(h, &types.SignedHeader{Header: &b.Header, Commit: signed}, b))
		if h > 1 {
			if !b.LastBlockID.Equals(prev.BlockID) {
				t.Fatal("incomplete parent linkage")
			}
			must(t, verifier.Validators.VerifyCommit(chain.ChainID, prev.BlockID, h-1, b.LastCommit))
			response, err := history.LoadFinalizeBlockResponse(h - 1)
			must(t, err)
			if !bytes.Equal(b.AppHash, response.AppHash) || !bytes.Equal(b.LastResultsHash, sm.TxResultsHash(response.TxResults)) {
				t.Fatal("successor commitment", h)
			}
		}
		connections := proxy.NewAppConns(proxy.NewLocalClientCreator(a), proxy.NopMetrics())
		must(t, connections.Start())
		executor := sm.NewBlockExecutor(history, log.NewNopLogger(), connections.Consensus(), &mempool.NopMempool{}, sm.EmptyEvidencePool{}, blocks)
		accepted, err := executor.ProcessProposal(b, chain)
		must(t, err)
		if !accepted {
			t.Fatalf("rejected valid proposal %d", h)
		}
		blocks.SaveBlock(b, parts, signed)
		chain, err = executor.ApplyBlock(chain, id, b)
		must(t, err)
		must(t, connections.Stop())
		must(t, a.Close())
		a = application(t, path)
		state, err := a.store.Snapshot()
		must(t, err)
		hash := state.AppHash()
		if state.Height() != h || !bytes.Equal(hash[:], chain.AppHash) || state.Totals().Burned.String() != v.States[min(h, 3)].Burned {
			t.Fatal("reopen mismatch", h)
		}
		if h >= 2 {
			for i, amount := range state.Totals().Rewards {
				want := "475334331155161"
				if i == 3 {
					want = "0"
				}
				if amount.String() != want {
					t.Fatal("unexpected payout", h, i, amount)
				}
			}
		}
		t.Logf("height=%d app=%x results=%x fees=%s rewards=%v", h, chain.AppHash, chain.LastResultsHash, state.Totals().Burned, state.Totals().Rewards)
		prev = signed
	}
	must(t, a.Close())
}

func signedFixtureBlock(t *testing.T, chain sm.State, prev *types.Commit) (*types.Block, *types.PartSet, *types.Commit) {
	t.Helper()
	h := chain.LastBlockHeight + 1
	v, _ := fixture(t)
	keys := make(map[string]ml.PrivKey)
	for i := range 4 {
		seed := [ml.SeedSize]byte{byte(11 + i)}
		key, err := ml.GenPrivKeyFromSeed(seed[:])
		must(t, err)
		keys[string(key.PubKey().Address())] = key
	}
	var txs types.Txs
	if h == 1 {
		txs = types.Txs{decode(t, v.Transfer.Raw)}
	}
	if h == 3 {
		txs = types.Txs{decode(t, v.Reward.Raw)}
	}
	b, err := chain.MakeBlock(h, txs, prev, nil, chain.Validators.GetProposer().Address)
	must(t, err)
	parts, err := b.MakePartSet(types.BlockPartSizeBytes)
	must(t, err)
	id := types.BlockID{Hash: b.Hash(), PartSetHeader: parts.Header()}
	signed := &types.Commit{Height: h, BlockID: id, Signatures: make([]types.CommitSig, 4)}
	stamp := b.Time.Add(time.Nanosecond)
	if h == 1 {
		stamp = b.Time.Add(time.Second)
	}
	for i, val := range chain.Validators.Validators {
		if h == 1 && i == 3 {
			signed.Signatures[i] = types.NewCommitSigAbsent()
			continue
		}
		signed.Signatures[i] = types.CommitSig{BlockIDFlag: types.BlockIDFlagCommit, ValidatorAddress: val.Address, Timestamp: stamp}
		key := keys[string(val.Address)]
		sig, err := key.Sign(signed.VoteSignBytes(b.ChainID, int32(i)))
		must(t, err)
		signed.Signatures[i].Signature = sig
	}
	return b, parts, signed
}
