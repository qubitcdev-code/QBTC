package qledger

import (
	"bytes"
	"testing"
	"time"

	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

// Use only public fixture keys and real CometBFT vote sign bytes.
func proofCommit(t *testing.T, doc *types.GenesisDoc, b *types.Block, last types.BlockIDFlag) *types.Commit {
	t.Helper()
	parts, err := b.MakePartSet(types.BlockPartSizeBytes)
	if err != nil {
		t.Fatal(err)
	}
	c := &types.Commit{Height: b.Height, BlockID: types.BlockID{Hash: b.Header.Hash(), PartSetHeader: parts.Header()}, Signatures: make([]types.CommitSig, 4)}
	for j := range 4 {
		seed := [ml.SeedSize]byte{byte(11 + j)}
		key, err := ml.GenPrivKeyFromSeed(seed[:])
		if err != nil {
			t.Fatal(err)
		}
		for i, v := range doc.Validators {
			if !bytes.Equal(v.Address, key.PubKey().Address()) {
				continue
			}
			flag := types.BlockIDFlagCommit
			if i == 3 {
				flag = last
			}
			if flag == types.BlockIDFlagAbsent {
				c.Signatures[i] = types.NewCommitSigAbsent()
				continue
			}
			c.Signatures[i] = types.CommitSig{BlockIDFlag: flag, ValidatorAddress: bytes.Clone(v.Address), Timestamp: b.Time.Add(time.Second)}
			c.Signatures[i].Signature, err = key.Sign(c.VoteSignBytes(doc.ChainID, int32(i)))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	return c
}

func TestVerifyBlock(t *testing.T) {
	doc, err := EngineGenesis(ledgerManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	chain, err := sm.MakeGenesisState(doc)
	if err != nil {
		t.Fatal(err)
	}
	chain.Version.Consensus.App = AppVersion
	chain.AppHash = bytes.Repeat([]byte{1}, 32)
	chain.LastResultsHash = sm.TxResultsHash(nil)
	makeBlock := func(c *types.Commit) *types.Block {
		t.Helper()
		b, err := chain.MakeBlock(chain.LastBlockHeight+1, []types.Tx{{1, 2}}, c, nil, doc.Validators[0].Address)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	reject := func(prev, b *types.Block, c *types.Commit) {
		t.Helper()
		if _, err := VerifyBlock(doc, prev, b, c); err == nil {
			t.Fatal("accepted invalid proof")
		}
	}
	first := makeBlock(&types.Commit{})
	decision := proofCommit(t, doc, first, types.BlockIDFlagCommit)
	input, err := VerifyBlock(doc, nil, first, decision)
	if err != nil || len(input.Votes) != 0 || input.Height != 1 || !bytes.Equal(input.Hash[:], decision.BlockID.Hash) {
		t.Fatal(input, err)
	}
	reject(first, first, decision)
	reject(nil, first, nil)
	reject(nil, nil, decision)
	bad := makeBlock(&types.Commit{Round: 1})
	reject(nil, bad, proofCommit(t, doc, bad, types.BlockIDFlagCommit))
	chain.LastBlockID, chain.LastBlockHeight, chain.LastBlockTime = decision.BlockID, 1, first.Time
	chain.LastValidators = chain.Validators
	for _, flag := range []types.BlockIDFlag{types.BlockIDFlagAbsent, types.BlockIDFlagNil} {
		// The RPC decision had all four signatures. Only the embedded vote
		// flags may determine the next block's participation credits.
		embedded := proofCommit(t, doc, first, flag)
		second := makeBlock(embedded)
		c := proofCommit(t, doc, second, types.BlockIDFlagCommit)
		got, err := VerifyBlock(doc, first, second, c)
		if err != nil || got.Height != 2 || len(got.Votes) != 4 || got.Votes[3].Flag != flag || got.Votes[3].Address != [20]byte(doc.Validators[3].Address) || got.Votes[3].Power != doc.Validators[3].Power {
			t.Fatal(got, err)
		}
		reject(nil, second, c)
		second.Txs[0][0] ^= 1
		reject(first, second, c)
		if got.Transactions[0][0] != 1 {
			t.Fatal("execution inputs alias RPC data")
		}
		second.Txs[0][0] ^= 1
		c.Signatures[3].ValidatorAddress[0] ^= 1
		reject(first, second, c)
		c.Signatures[3] = types.NewCommitSigAbsent()
		c.Signatures[2] = types.NewCommitSigAbsent()
		reject(first, second, c)
	}
	for _, field := range []string{"address", "signature", "nil", "absence", "time", "parent", "quorum", "proposer", "commit-time"} {
		t.Run(field, func(t *testing.T) {
			c := proofCommit(t, doc, first, types.BlockIDFlagNil)
			b := makeBlock(c)
			switch field {
			case "address":
				c.Signatures[0].ValidatorAddress[0] ^= 1
			case "signature":
				c.Signatures[0].Signature[0] ^= 1
			case "nil":
				c.Signatures[3].Signature[0] ^= 1
			case "absence":
				c.Signatures[3].BlockIDFlag = types.BlockIDFlagAbsent
			case "time":
				b.Time = b.Time.Add(time.Nanosecond)
			case "parent":
				b.LastBlockID.PartSetHeader.Total++
			case "quorum":
				c.Signatures[0] = types.NewCommitSigAbsent()
			case "proposer":
				b.ProposerAddress = make([]byte, 20)
			case "commit-time":
				c.Signatures[1].Timestamp = c.Signatures[1].Timestamp.Add(time.Nanosecond)
			}
			// Reconstruct the block so the modified last commit is included
			// in both the block hash and the part set, then re-sign the decision.
			c = &types.Commit{Height: c.Height, Round: c.Round, BlockID: c.BlockID, Signatures: c.Signatures}
			fresh := types.MakeBlock(2, b.Txs, c, nil)
			b.LastCommit = fresh.LastCommit
			b.LastCommitHash = fresh.LastCommitHash
			signed := proofCommit(t, doc, b, types.BlockIDFlagCommit)
			verifier := finality.Verifier{ChainID: doc.ChainID, AppVersion: AppVersion, Validators: chain.Validators}
			if err := verifier.VerifyCommit(2, &types.SignedHeader{Header: &b.Header, Commit: signed}); err != nil {
				t.Fatal("fixture must have a valid successor decision", err)
			}
			reject(first, b, signed)
		})
	}
}
