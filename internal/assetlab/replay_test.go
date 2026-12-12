package assetlab

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	core "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

type labHistory struct {
	commits map[int64]*core.ResultCommit
	blocks  map[int64]*core.ResultBlock
	results map[int64]*core.ResultBlockResults
}

func (h labHistory) Commit(_ context.Context, height *int64) (*core.ResultCommit, error) {
	return h.commits[*height], nil
}

func (h labHistory) Block(_ context.Context, height *int64) (*core.ResultBlock, error) {
	return h.blocks[*height], nil
}

func (h labHistory) BlockResults(_ context.Context, height *int64) (*core.ResultBlockResults, error) {
	return h.results[*height], nil
}

// Sign the actual block parts with four fresh test validators. Header edits
// happen before signing to distinguish bad anchors from bad signatures.
func signedLabHistory(t *testing.T, change func(*types.Header), parent func(*types.Commit)) (*Manifest, labHistory) {
	t.Helper()
	keys := make(map[string]cometml.PrivKey)
	var validators []string
	for range 4 {
		key, err := cometml.GenPrivKey()
		if err != nil {
			t.Fatal(err)
		}
		pub := key.PubKey()
		keys[string(pub.Address())] = key
		validators = append(validators, fmt.Sprintf(`{"public_key":"%x","power":1}`, pub.Bytes()))
	}
	slices.Sort(validators)
	var base map[string]json.RawMessage
	if err := json.Unmarshal(labBase(t), &base); err != nil {
		t.Fatal(err)
	}
	var entries []json.RawMessage
	for _, v := range validators {
		entries = append(entries, json.RawMessage(v))
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	base["validators"] = raw
	wrapper, err := json.Marshal(map[string]any{"experiment": "QAL1", "base": base})
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifest(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := state.MakeGenesisState(m.CometGenesis())
	if err != nil {
		t.Fatal(err)
	}
	network := m.NetworkID()
	ledger, err := New(network, m.Allocations())
	if err != nil {
		t.Fatal(err)
	}
	initial := ledger.AppHash()
	engine.Version.Consensus.App = Schema
	engine.AppHash = initial[:]
	engine.LastResultsHash = state.TxResultsHash(nil)
	owner, key := labIdentity(1)
	fee := utxo.AmountFromUint64(10)
	changeAmount, err := m.Allocations()[0].Amount.Sub(fee)
	if err != nil {
		t.Fatal(err)
	}
	issue, issued := signedOperation(t, Body{Network: network, Op: Issue, Recipient: owner,
		Quantity: utxo.AmountFromUint64(1000), Fee: fee, Change: changeAmount,
		Native: utxo.Outpoint{TxID: hash("genesis", network[:])}}, key)
	secondFee := utxo.AmountFromUint64(2)
	secondChange, err := changeAmount.Sub(secondFee)
	if err != nil {
		t.Fatal(err)
	}
	// Spend both outputs of the issuance at index one of the same block.
	move, _ := signedOperation(t, Body{Network: network, Op: Transfer, Asset: issued.IssuedID, Recipient: owner,
		Quantity: utxo.AmountFromUint64(250), Fee: secondFee, Change: secondChange,
		Native: utxo.Outpoint{TxID: issued.ID}, Tokens: []utxo.Outpoint{{TxID: issued.ID, Index: 1}}}, key)
	h := labHistory{map[int64]*core.ResultCommit{}, map[int64]*core.ResultBlock{}, map[int64]*core.ResultBlockResults{}}
	previous := &types.Commit{}
	for height := int64(1); height <= 2; height++ {
		var txs types.Txs
		if height == 1 {
			txs = types.Txs{issue, move}
		}
		block, err := engine.MakeBlock(height, txs, previous, nil, engine.Validators.GetProposer().Address)
		if err != nil {
			t.Fatal(err)
		}
		if height == 2 && change != nil {
			change(&block.Header)
		}
		parts, err := block.MakePartSet(types.BlockPartSizeBytes)
		if err != nil {
			t.Fatal(err)
		}
		id := types.BlockID{Hash: block.Header.Hash(), PartSetHeader: parts.Header()}
		commit := &types.Commit{Height: height, BlockID: id, Signatures: make([]types.CommitSig, 4)}
		for i, v := range engine.Validators.Validators {
			commit.Signatures[i] = types.CommitSig{BlockIDFlag: types.BlockIDFlagCommit, ValidatorAddress: v.Address, Timestamp: block.Time.Add(time.Second)}
			sig, err := keys[string(v.Address)].Sign(commit.VoteSignBytes(block.ChainID, int32(i)))
			if err != nil {
				t.Fatal(err)
			}
			commit.Signatures[i].Signature = sig
		}
		if err := engine.Validators.VerifyCommit(block.ChainID, id, height, commit); err != nil {
			t.Fatal(err)
		}
		h.commits[height] = core.NewResultCommit(&block.Header, commit, true)
		h.blocks[height] = &core.ResultBlock{BlockID: id, Block: block}
		if height == 1 {
			if err := ledger.ApplyBlock(1, txs.ToSliceOfBytes()); err != nil {
				t.Fatal(err)
			}
			app := ledger.AppHash()
			results := []*abci.ExecTxResult{{}, {}}
			h.results[1] = &core.ResultBlockResults{Height: 1, TxsResults: results, AppHash: app[:]}
			engine.LastBlockID = id
			engine.LastValidators = engine.Validators
			engine.Validators = engine.NextValidators
			engine.AppHash = app[:]
			engine.LastResultsHash = state.TxResultsHash(results)
			// The embedded parent and RPC commit may contain different vote subsets.
			previous = &types.Commit{Height: height, BlockID: id, Signatures: slices.Clone(commit.Signatures)}
			if parent != nil {
				parent(previous)
				// A nil precommit signs a different block ID.
				for i, vote := range previous.Signatures {
					if vote.BlockIDFlag == types.BlockIDFlagNil {
						key := keys[string(vote.ValidatorAddress)]
						sig, err := key.Sign(previous.VoteSignBytes(block.ChainID, int32(i)))
						if err != nil {
							t.Fatal(err)
						}
						previous.Signatures[i].Signature = sig
					}
				}
			}
		}
	}
	return m, h
}

func TestLabReplayVerifiedHistory(t *testing.T) {
	m, h := signedLabHistory(t, nil, nil)
	report, err := Replay(t.Context(), h, m, 1)
	if err != nil || report == nil {
		t.Fatalf("valid replay failed: %v", err)
	}
	tx, err := Decode(h.blocks[1].Block.Txs[0])
	if err != nil {
		t.Fatal(err)
	}
	second, err := Decode(h.blocks[1].Block.Txs[1])
	if err != nil {
		t.Fatal(err)
	}
	wantSecond := Receipt{TransportHash: hex.EncodeToString(h.blocks[1].Block.Txs[1].Hash()), Height: 1, Index: 1, ID: hex.EncodeToString(second.ID[:]), Fee: second.Fee}
	owner := report.Owners[hex.EncodeToString(tx.Owner[:])]
	asset := hex.EncodeToString(tx.IssuedID[:])
	want := Receipt{TransportHash: hex.EncodeToString(h.blocks[1].Block.Txs[0].Hash()), Height: 1, Index: 0, ID: hex.EncodeToString(tx.ID[:]), Fee: tx.Fee}
	if report.ChainID != m.ChainID() || report.Height != 1 || report.BlockHash != hex.EncodeToString(h.blocks[1].BlockID.Hash) ||
		report.AppHash != hex.EncodeToString(h.results[1].AppHash) || report.ResultsHash != hex.EncodeToString(h.commits[2].LastResultsHash) ||
		report.NativeSupply != m.Allocations()[0].Amount || report.Burned != utxo.AmountFromUint64(12) || len(report.Assets) != 1 || report.Assets[asset] != tx.Quantity ||
		len(report.Owners) != 1 || owner == nil || owner.Native != second.Change || owner.Assets[asset] != tx.Quantity ||
		!slices.Equal(report.Transactions, []Receipt{want, wantSecond}) {
		t.Fatalf("unexpected report: %+v", report)
	}
	for _, height := range []int64{-1, 0, math.MaxInt64} {
		if report, err := Replay(t.Context(), h, m, height); err == nil || report != nil {
			t.Fatalf("accepted invalid target %d", height)
		}
	}
	h.commits[2].Commit.Signatures[3] = types.NewCommitSigAbsent()
	if report, err := Replay(t.Context(), h, m, 1); err != nil || report == nil {
		t.Fatalf("three valid block votes should suffice: %v", err)
	}
}

func TestLabReplayRejectedEvidence(t *testing.T) {
	for name, mutate := range map[string]func(labHistory){
		"missing successor":      func(h labHistory) { delete(h.commits, 2) },
		"missing header":         func(h labHistory) { h.commits[1].Header = nil },
		"missing commit":         func(h labHistory) { h.commits[2].Commit = nil },
		"missing block response": func(h labHistory) { delete(h.blocks, 1) },
		"missing block":          func(h labHistory) { h.blocks[1].Block = nil },
		"missing last commit":    func(h labHistory) { h.blocks[2].Block.LastCommit = nil },
		"missing results":        func(h labHistory) { delete(h.results, 1) },
		"insufficient votes": func(h labHistory) {
			h.commits[2].Commit.Signatures[2] = types.NewCommitSigAbsent()
			h.commits[2].Commit.Signatures[3] = types.NewCommitSigAbsent()
		},
		"wrong RPC vote address": func(h labHistory) {
			votes := h.commits[2].Commit.Signatures
			votes[0].ValidatorAddress = votes[1].ValidatorAddress
		},
		"invalid fourth vote":       func(h labHistory) { h.commits[2].Commit.Signatures[3].Signature[0] ^= 1 },
		"truncated commit":          func(h labHistory) { h.commits[2].Commit.Signatures = h.commits[2].Commit.Signatures[:3] },
		"block ID":                  func(h labHistory) { h.blocks[1].BlockID.PartSetHeader.Total++ },
		"modified wire transaction": func(h labHistory) { h.blocks[1].Block.Txs[0][0] ^= 1 },
		"wrong results height":      func(h labHistory) { h.results[1].Height++ },
		"result count":              func(h labHistory) { h.results[1].TxsResults = nil },
		"invalid result":            func(h labHistory) { h.results[1].TxsResults[0] = nil },
		"result data":               func(h labHistory) { h.results[1].TxsResults[0].Data = []byte{1} },
		"uncommitted log":           func(h labHistory) { h.results[1].TxsResults[0].Log = "unexpected" },
		"validator update":          func(h labHistory) { h.results[1].ValidatorUpdates = []abci.ValidatorUpdate{{Power: 2}} },
		"result app hash":           func(h labHistory) { h.results[1].AppHash = bytes.Repeat([]byte{1}, 32) },
	} {
		t.Run(name, func(t *testing.T) {
			m, h := signedLabHistory(t, nil, nil)
			mutate(h)
			if report, err := Replay(t.Context(), h, m, 1); err == nil || report != nil {
				t.Fatalf("expected rejection without a report, got %+v, error %v", report, err)
			}
		})
	}
}

func TestLabReplaySignedSuccessorAnchors(t *testing.T) {
	for name, mutate := range map[string]func(*types.Header){
		"changed consensus hash":  func(h *types.Header) { h.ConsensusHash = bytes.Repeat([]byte{8}, 32) },
		"foreign chain":           func(h *types.Header) { h.ChainID = "qal1-other" },
		"wrong app version":       func(h *types.Header) { h.Version.App = utxo.AppVersion },
		"foreign validators":      func(h *types.Header) { h.ValidatorsHash = bytes.Repeat([]byte{1}, 32) },
		"changed next validators": func(h *types.Header) { h.NextValidatorsHash = bytes.Repeat([]byte{2}, 32) },
		"parent hash":             func(h *types.Header) { h.LastBlockID.Hash = bytes.Repeat([]byte{3}, 32) },
		"parent part set":         func(h *types.Header) { h.LastBlockID.PartSetHeader.Hash = bytes.Repeat([]byte{4}, 32) },
		"successor app hash":      func(h *types.Header) { h.AppHash = bytes.Repeat([]byte{5}, 32) },
		"successor results hash":  func(h *types.Header) { h.LastResultsHash = bytes.Repeat([]byte{6}, 32) },
	} {
		t.Run(name, func(t *testing.T) {
			m, h := signedLabHistory(t, mutate, nil)
			if report, err := Replay(t.Context(), h, m, 1); err == nil || report != nil {
				t.Fatalf("accepted inconsistent signed successor: %+v, error %v", report, err)
			}
		})
	}
}

func TestLabReplayEmbeddedCommit(t *testing.T) {
	m, h := signedLabHistory(t, nil, func(c *types.Commit) {
		c.Signatures[3] = types.NewCommitSigAbsent()
	})
	if report, err := Replay(t.Context(), h, m, 1); err != nil || report == nil {
		t.Fatalf("rejected valid alternate parent quorum: %v", err)
	}
	m, h = signedLabHistory(t, nil, func(c *types.Commit) {
		c.Signatures[3].Signature = bytes.Clone(c.Signatures[3].Signature)
		c.Signatures[3].Signature[0] ^= 1
	})
	if report, err := Replay(t.Context(), h, m, 1); err == nil || report != nil {
		t.Fatal("accepted a signed block with an invalid embedded parent vote")
	}
}

func TestLabReplayVotersFromSuccessor(t *testing.T) {
	for _, missing := range []string{"absent", "nil"} {
		t.Run(missing, func(t *testing.T) {
			m, h := signedLabHistory(t, nil, func(c *types.Commit) {
				if missing == "absent" {
					c.Signatures[1] = types.NewCommitSigAbsent()
				} else {
					c.Signatures[1].BlockIDFlag = types.BlockIDFlagNil
				}
			})
			parent := h.commits[1].Commit
			var expected []string
			for _, i := range []int{0, 2, 3} {
				expected = append(expected, hex.EncodeToString(parent.Signatures[i].ValidatorAddress))
			}
			// Neither endpoint's RPC vote subset is the embedded subset.
			original := slices.Clone(parent.Signatures)
			var first []byte
			for _, absent := range []int{0, 3} {
				parent.Signatures = slices.Clone(original)
				parent.Signatures[absent] = types.NewCommitSigAbsent()
				report, err := Replay(t.Context(), h, m, 1)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(report)
				if err != nil {
					t.Fatal(err)
				}
				var decoded struct {
					Voters []string `json:"voters"`
				}
				if err := json.Unmarshal(raw, &decoded); err != nil || !slices.Equal(decoded.Voters, expected) {
					t.Fatalf("embedded voters %v, want %v, error %v", decoded.Voters, expected, err)
				}
				if first != nil && !bytes.Equal(raw, first) {
					t.Fatal("changing the RPC vote subset changed the report")
				}
				first = raw
			}
		})
	}
}

func TestLabReplayRejectsWrongEmbeddedAddress(t *testing.T) {
	m, h := signedLabHistory(t, nil, func(c *types.Commit) {
		c.Signatures[0].ValidatorAddress = c.Signatures[1].ValidatorAddress
	})
	if report, err := Replay(t.Context(), h, m, 1); err == nil || report != nil {
		t.Fatal("accepted a signed successor with a mislabeled parent vote")
	}
}
