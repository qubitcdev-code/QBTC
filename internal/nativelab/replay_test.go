package nativelab

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"maps"
	"math"
	"testing"

	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	core "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

type auditFixture struct {
	commits map[int64]*core.ResultCommit
	blocks  map[int64]*core.ResultBlock
	results map[int64]*core.ResultBlockResults
}

func (a auditFixture) Commit(_ context.Context, h *int64) (*core.ResultCommit, error) {
	return a.commits[*h], nil
}
func (a auditFixture) Block(_ context.Context, h *int64) (*core.ResultBlock, error) {
	return a.blocks[*h], nil
}
func (a auditFixture) BlockResults(_ context.Context, h *int64) (*core.ResultBlockResults, error) {
	return a.results[*h], nil
}

func auditHistory(t *testing.T) (auditFixture, *State) {
	t.Helper()
	r := openRig(t, t.TempDir(), interruption{})
	chain := r.initialize(t)
	prev := &types.Commit{}
	a := auditFixture{map[int64]*core.ResultCommit{}, map[int64]*core.ResultBlock{}, map[int64]*core.ResultBlockResults{}}
	var want *State
	for h := int64(1); h <= 4; h++ {
		chain, prev = r.advance(t, chain, prev)
		b := r.blocks.LoadBlock(h)
		a.blocks[h] = &core.ResultBlock{BlockID: chain.LastBlockID, Block: b}
		a.commits[h] = core.NewResultCommit(&b.Header, prev, true)
		resp, err := r.history.LoadFinalizeBlockResponse(h)
		must(t, err)
		a.results[h] = &core.ResultBlockResults{Height: h, TxsResults: resp.TxResults, AppHash: resp.AppHash}
		if h == 3 {
			want, err = r.app.store.Snapshot()
			must(t, err)
		}
	}
	return a, want
}

func TestSignedSupplyAudit(t *testing.T) {
	v, _ := fixture(t)
	raw := decode(t, v.Manifest)
	a, want := auditHistory(t)
	report, err := Replay(t.Context(), a, raw, 3)
	must(t, err)
	hash := want.AppHash()
	sum, err := report.Outstanding.Add(report.Burned)
	must(t, err)
	if report.Height != 3 || report.AppHash != hex.EncodeToString(hash[:]) || report.Burned.String() != "3" || report.Gross != sum || report.Gross != want.Totals().Gross || report.Rewards != want.Totals().Rewards || !report.Issued["reserve"].IsZero() || len(report.Issued) != 6 {
		t.Fatal("wrong supply", report)
	}
	balances := map[string]utxo.Amount{}
	for _, coin := range want.coins {
		owner := hex.EncodeToString(coin.Owner[:])
		balances[owner], err = balances[owner].Add(coin.Value)
		must(t, err)
	}
	if !maps.Equal(report.Balances, balances) {
		t.Fatal("owner balances")
	}
	for i, name := range []string{"mining", "quiz", "security", "treasury", "contributors", "reserve"} {
		if value, ok := report.Issued[name]; !ok || value != want.Totals().Issued[i] {
			t.Fatal("issued", name)
		}
	}
	before, err := json.Marshal(report)
	must(t, err)
	// Add a valid fourth vote to the separate commit returned by RPC.
	// Block two still embeds the original three votes.
	c := a.commits[1].Commit
	key := auditKey(t, a.commits[2].Commit.Signatures[3].ValidatorAddress)
	c.Signatures[3] = types.CommitSig{BlockIDFlag: types.BlockIDFlagCommit, ValidatorAddress: key.PubKey().Address(), Timestamp: c.Signatures[0].Timestamp}
	c.Signatures[3].Signature, err = key.Sign(c.VoteSignBytes(report.ChainID, 3))
	must(t, err)
	a.commits[4].CanonicalCommit = false
	for h := int64(1); h <= 4; h++ {
		a.blocks[h] = auditRoundTrip(t, a.blocks[h])
		a.commits[h] = auditRoundTrip(t, a.commits[h])
		a.results[h] = auditRoundTrip(t, a.results[h])
	}
	again, err := Replay(t.Context(), a, raw, 3)
	must(t, err)
	after, err := json.Marshal(again)
	must(t, err)
	if !bytes.Equal(before, after) || !again.Rewards[3].IsZero() {
		t.Fatal("RPC votes changed rewards")
	}
	t.Log(string(after))
}

func TestAuditRejectsIncompleteHistory(t *testing.T) {
	v, _ := fixture(t)
	raw := decode(t, v.Manifest)
	a, _ := auditHistory(t)
	reject := func(h int64) {
		t.Helper()
		if report, err := Replay(t.Context(), a, raw, h); err == nil || report != nil {
			t.Fatal("accepted inconsistent history", h)
		}
	}
	for _, h := range []int64{-1, 0, 4, math.MaxInt64} {
		reject(h)
	}
	c := a.commits[4]
	delete(a.commits, 4)
	reject(3)
	a.commits[4] = c
	entry := a.results[3]
	entry.TxsResults[0].Log = "unexpected"
	reject(3)
	entry.TxsResults[0].Log = ""
	entry.AppHash[0] ^= 1
	reject(3)
	entry.AppHash[0] ^= 1
	original := a.blocks[3].BlockID
	a.blocks[3].BlockID = types.BlockID{}
	reject(3)
	a.blocks[3].BlockID = original
	sig := c.Commit.Signatures[0].Signature
	sig[0] ^= 1
	reject(3)
	sig[0] ^= 1
	if _, err := Replay(t.Context(), a, raw, 3); err != nil {
		t.Fatal(err)
	}
}

func auditRoundTrip[T any](t *testing.T, v *T) *T {
	t.Helper()
	raw, err := cmtjson.Marshal(v)
	must(t, err)
	var out T
	must(t, cmtjson.Unmarshal(raw, &out))
	return &out
}

func auditKey(t *testing.T, address []byte) ml.PrivKey {
	t.Helper()
	for i := byte(11); i <= 14; i++ {
		seed := [ml.SeedSize]byte{i}
		key, err := ml.GenPrivKeyFromSeed(seed[:])
		must(t, err)
		if bytes.Equal(key.PubKey().Address(), address) {
			return key
		}
	}
	t.Fatal("unknown fixture validator")
	return ml.PrivKey{}
}

func TestSignedWrongSuccessor(t *testing.T) {
	v, _ := fixture(t)
	raw := decode(t, v.Manifest)
	a, _ := auditHistory(t)
	for _, field := range []string{"application", "results", "slot", "nil vote", "time"} {
		t.Run(field, func(t *testing.T) {
			copy := auditFixture{maps.Clone(a.commits), maps.Clone(a.blocks), a.results}
			b := auditRoundTrip(t, a.blocks[4]).Block
			c := auditRoundTrip(t, a.commits[4]).Commit
			switch field {
			case "application":
				b.AppHash[0] ^= 1
			case "results":
				b.LastResultsHash[0] ^= 1
			case "time":
				b.Time = b.Time.Add(1)
			case "slot":
				b.LastCommit.Signatures[0].ValidatorAddress[0] ^= 1
			case "nil vote":
				b.LastCommit.Signatures[0].BlockIDFlag = types.BlockIDFlagNil
			}
			b.LastCommitHash = b.LastCommit.Hash()
			parts, err := b.MakePartSet(types.BlockPartSizeBytes)
			must(t, err)
			c.BlockID = types.BlockID{Hash: b.Hash(), PartSetHeader: parts.Header()}
			for i, sig := range c.Signatures {
				c.Signatures[i].Signature, err = auditKey(t, sig.ValidatorAddress).Sign(c.VoteSignBytes(b.ChainID, int32(i)))
				must(t, err)
			}
			copy.blocks[4] = &core.ResultBlock{Block: b, BlockID: c.BlockID}
			copy.commits[4] = core.NewResultCommit(&b.Header, c, false)
			doc, err := EngineGenesis(raw)
			must(t, err)
			var vals []*types.Validator
			for _, val := range doc.Validators {
				vals = append(vals, types.NewValidator(val.PubKey, val.Power))
			}
			must(t, types.NewValidatorSet(vals).VerifyCommit(doc.ChainID, c.BlockID, 4, c))
			if got, err := Replay(t.Context(), copy, raw, 3); err == nil || got != nil {
				t.Fatal("accepted inconsistent signed successor")
			}
		})
	}
}
