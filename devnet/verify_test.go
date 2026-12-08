package devnet

import (
	"bytes"
	"crypto/sha256"
	"os"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtversion "github.com/cometbft/cometbft/proto/tendermint/version"
	"github.com/cometbft/cometbft/types"
	"github.com/cometbft/cometbft/version"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

func TestFullCommitVerification(t *testing.T) {
	verifier, keys := verifierFixture(t)
	block, absent, nilVote := types.BlockIDFlagCommit, types.BlockIDFlagAbsent, types.BlockIDFlagNil
	fourBlocks := [4]types.BlockIDFlag{block, block, block, block}
	threeBlocksNil := [4]types.BlockIDFlag{block, block, block, nilVote}
	for _, tc := range []struct {
		name   string
		flags  [4]types.BlockIDFlag
		change func(*types.Commit)
		want   bool
	}{
		{name: "four block votes", flags: fourBlocks, want: true},
		{name: "three block votes and absent", flags: [4]types.BlockIDFlag{block, block, block, absent}, want: true},
		{name: "three block votes and signed nil", flags: threeBlocksNil, want: true},
		{name: "insufficient quorum", flags: [4]types.BlockIDFlag{block, block, absent, nilVote}},
		{name: "compact", flags: fourBlocks, change: func(c *types.Commit) { c.Signatures = c.Signatures[:3] }},
		{name: "invalid fourth block signature", flags: fourBlocks, change: corruptFourthSignature},
		{name: "invalid fourth nil signature", flags: threeBlocksNil, change: corruptFourthSignature},
		{name: "incorrect slot address", flags: fourBlocks, change: func(c *types.Commit) {
			c.Signatures[3].ValidatorAddress = c.Signatures[0].ValidatorAddress
		}},
		{name: "malformed absent signature", flags: [4]types.BlockIDFlag{block, block, block, absent}, change: func(c *types.Commit) {
			c.Signatures[3].Signature = []byte{1}
		}},
		{name: "out-of-range timestamp", flags: threeBlocksNil, change: func(c *types.Commit) {
			c.Signatures[3].Timestamp = time.Date(10_000, 1, 1, 0, 0, 0, 0, time.UTC)
		}},
		{name: "incomplete block ID", flags: fourBlocks, change: func(c *types.Commit) {
			c.BlockID.PartSetHeader = types.PartSetHeader{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signed := signFixture(t, verifier, keys, tc.flags)
			if tc.change != nil {
				tc.change(signed.Commit)
			}
			if err := verifier.VerifyCommit(1, signed); (err == nil) != tc.want {
				t.Fatalf("verify returned %v, want valid=%t", err, tc.want)
			}
		})
	}
}

func verifierFixture(t *testing.T) (*Verifier, map[string]cometml.PrivKey) {
	t.Helper()
	raw, err := os.ReadFile("../genesis/testdata/devnet-v0.1.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := genesis.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	verifier := NewVerifier(m)
	keys := make(map[string]cometml.PrivKey)
	for i := byte(0xa1); i <= 0xa4; i++ {
		seed := [32]byte{i}
		key, err := cometml.GenPrivKeyFromSeed(seed[:])
		if err != nil {
			t.Fatal(err)
		}
		keys[string(key.PubKey().Address())] = key
	}
	return verifier, keys
}

func corruptFourthSignature(commit *types.Commit) {
	commit.Signatures[3].Signature[0] ^= 1
}

func signFixture(t *testing.T, verifier *Verifier, keys map[string]cometml.PrivKey, flags [4]types.BlockIDFlag) *types.SignedHeader {
	t.Helper()
	vals := verifier.validators
	header := &types.Header{
		Version: cmtversion.Consensus{Block: version.BlockProtocol, App: utxo.AppVersion},
		ChainID: verifier.chainID, Height: 1, Time: time.Unix(1, 0).UTC(),
		ValidatorsHash: vals.Hash(), NextValidatorsHash: vals.Hash(),
		ProposerAddress: vals.Validators[0].Address,
	}
	partHash := sha256.Sum256([]byte("QBTC test part set"))
	return signFixtureHeader(t, verifier, keys, flags, header, types.PartSetHeader{Total: 1, Hash: partHash[:]})
}

func signFixtureHeader(t *testing.T, verifier *Verifier, keys map[string]cometml.PrivKey, flags [4]types.BlockIDFlag,
	header *types.Header, parts types.PartSetHeader,
) *types.SignedHeader {
	t.Helper()
	commit := &types.Commit{
		Height:     header.Height,
		BlockID:    types.BlockID{Hash: header.Hash(), PartSetHeader: parts},
		Signatures: make([]types.CommitSig, len(flags)),
	}
	for i, flag := range flags {
		if flag == types.BlockIDFlagAbsent {
			commit.Signatures[i] = types.NewCommitSigAbsent()
			continue
		}
		address := verifier.validators.Validators[i].Address
		commit.Signatures[i] = types.CommitSig{BlockIDFlag: flag, ValidatorAddress: address, Timestamp: header.Time}
		signature, err := keys[string(address)].Sign(commit.VoteSignBytes(header.ChainID, int32(i)))
		if err != nil {
			t.Fatal(err)
		}
		commit.Signatures[i].Signature = signature
	}
	return &types.SignedHeader{Header: header, Commit: commit}
}

func TestResultCommitment(t *testing.T) {
	empty, err := ResultCommitment(0, nil)
	if err != nil || len(empty) != sha256.Size {
		t.Fatalf("empty results hash: %x, %v", empty, err)
	}
	valid, err := ResultCommitment(1, []*abci.ExecTxResult{{}})
	if err != nil || bytes.Equal(valid, empty) {
		t.Fatalf("single result commitment: %x, %v", valid, err)
	}
	for _, result := range []*abci.ExecTxResult{nil, {Code: 1}, {Data: []byte{1}}, {GasUsed: 1}, {Log: "unexpected"}} {
		if _, err := ResultCommitment(1, []*abci.ExecTxResult{result}); err == nil {
			t.Fatalf("accepted unexpected result: %+v", result)
		}
	}
	if _, err := ResultCommitment(2, []*abci.ExecTxResult{{}}); err == nil {
		t.Fatal("accepted wrong transaction result count")
	}
}
