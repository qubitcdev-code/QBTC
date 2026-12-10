package devnet

import (
	"bytes"
	"crypto/sha256"
	"os"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtversion "github.com/cometbft/cometbft/proto/tendermint/version"
	"github.com/cometbft/cometbft/state"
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
		{name: "two block votes and two absences", flags: [4]types.BlockIDFlag{block, block, absent, absent}},
		{name: "unknown validator address", flags: fourBlocks, change: func(c *types.Commit) {
			c.Signatures[3].ValidatorAddress = bytes.Repeat([]byte{0xff}, len(c.Signatures[3].ValidatorAddress))
		}},
		{name: "reordered valid signatures", flags: fourBlocks, change: func(c *types.Commit) {
			c.Signatures[0], c.Signatures[3] = c.Signatures[3], c.Signatures[0]
		}},
		{name: "invalid vote flag", flags: fourBlocks, change: func(c *types.Commit) {
			c.Signatures[3].BlockIDFlag = types.BlockIDFlag(255)
		}},
		{name: "malformed absent timestamp", flags: [4]types.BlockIDFlag{block, block, block, absent}, change: func(c *types.Commit) {
			c.Signatures[3].Timestamp = time.Unix(1, 0).UTC()
		}},
		{name: "changed commit height", flags: fourBlocks, change: func(c *types.Commit) { c.Height++ }},
		{name: "changed commit round", flags: fourBlocks, change: func(c *types.Commit) { c.Round++ }},
		{name: "changed block hash", flags: fourBlocks, change: func(c *types.Commit) {
			c.BlockID.Hash = bytes.Clone(c.BlockID.Hash)
			c.BlockID.Hash[0] ^= 1
		}},
		{name: "changed block part set hash", flags: fourBlocks, change: func(c *types.Commit) {
			c.BlockID.PartSetHeader.Hash = bytes.Clone(c.BlockID.PartSetHeader.Hash)
			c.BlockID.PartSetHeader.Hash[0] ^= 1
		}},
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

func TestRejectCommitOutsideTrustedContext(t *testing.T) {
	verifier, keys := verifierFixture(t)
	vote := types.BlockIDFlagCommit
	flags := [4]types.BlockIDFlag{vote, vote, vote, vote}
	baseline := signFixture(t, verifier, keys, flags)

	for _, tc := range []struct {
		name   string
		change func(*types.Header)
	}{
		{"different chain", func(header *types.Header) { header.ChainID = "qbtc-other-test-chain" }},
		{"different height", func(header *types.Header) { header.Height++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := *baseline.Header
			tc.change(&header)
			signed := signFixtureHeader(t, verifier, keys, flags, &header, baseline.Commit.BlockID.PartSetHeader)
			local := *verifier
			local.chainID = header.ChainID
			if err := local.VerifyCommit(header.Height, signed); err != nil {
				t.Fatalf("fixture is not valid in its own context: %v", err)
			}
			if err := verifier.VerifyCommit(baseline.Height, signed); err == nil {
				t.Fatal("accepted a valid commit outside the requested chain or height")
			}
		})
	}
}

func TestVerifyTransactionBindsCommittedData(t *testing.T) {
	verifier, keys := verifierFixture(t)
	vote := types.BlockIDFlagCommit
	flags := [4]types.BlockIDFlag{vote, vote, vote, vote}
	baseline := signFixture(t, verifier, keys, flags)
	signedFor := func(txs types.Txs) *types.SignedHeader {
		header := *baseline.Header
		header.DataHash = txs.Hash()
		return signFixtureHeader(t, verifier, keys, flags, &header, baseline.Commit.BlockID.PartSetHeader)
	}

	key, secret := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	var witness utxo.Witness
	key.Pack(&witness.PublicKey)
	previous := utxo.Output{Amount: verifier.supply, ConditionType: utxo.ConditionMLDSA65, OwnerID: utxo.OwnerID(witness.PublicKey)}
	makeSpend := func(units uint64) []byte {
		output := previous
		output.Amount = utxo.AmountFromUint64(units)
		body := utxo.Body{
			NetworkID: verifier.networkID,
			Inputs:    []utxo.Outpoint{{TxID: utxo.GenesisTxID(verifier.networkID)}},
			Outputs:   []utxo.Output{output},
		}
		message, err := utxo.SpendMessage(body, 0, previous)
		if err != nil {
			t.Fatal(err)
		}
		if err := mldsa65.SignTo(secret, message, []byte(utxo.SpendContext), false, witness.Signature[:]); err != nil {
			t.Fatal(err)
		}
		raw, err := utxo.EncodeTransaction(utxo.Transaction{Body: body, Witnesses: []utxo.Witness{witness}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	raw := makeSpend(1)
	other := makeSpend(2)
	included := types.Txs{raw}
	unrelated := types.Txs{other}
	signed := signedFor(included)
	proof := included.Proof(0)
	wantID, _, err := utxo.TransactionIDs(raw)
	if err != nil {
		t.Fatal(err)
	}
	bodyID, transportID, err := verifier.VerifyTransaction(signed.Height, signed, raw, proof)
	if err != nil || bodyID != wantID || transportID != sha256.Sum256(raw) {
		t.Fatalf("exact transfer evidence returned %x, %x and %v", bodyID, transportID, err)
	}

	for _, tc := range []struct {
		name   string
		signed *types.SignedHeader
		raw    []byte
		proof  types.TxProof
	}{
		{"substituted broadcast bytes", signed, other, proof},
		{"signed empty block", signedFor(nil), raw, proof},
		{"signed unrelated block", signedFor(unrelated), raw, proof},
		{"mismatched proof", signed, raw, unrelated.Proof(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifier.VerifyCommit(tc.signed.Height, tc.signed); err != nil {
				t.Fatalf("fixture commit must authenticate: %v", err)
			}
			bodyID, transportID, err := verifier.VerifyTransaction(tc.signed.Height, tc.signed, tc.raw, tc.proof)
			if err == nil || bodyID != (utxo.Hash{}) || transportID != (utxo.Hash{}) {
				t.Fatalf("invalid transfer evidence returned %x, %x and %v", bodyID, transportID, err)
			}
		})
	}
}

func verifierFixture(t *testing.T) (*Verifier, map[string]cometml.PrivKey) {
	t.Helper()
	raw, err := os.ReadFile("../genesis/testdata/devnet-v2.json")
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
	// Change only a committed result field. The associated application state is unchanged.
	changed := []*abci.ExecTxResult{{Data: []byte{1}}}
	if bytes.Equal(state.TxResultsHash(changed), valid) {
		t.Fatal("the changed result data did not change the results hash")
	}
	if _, err := ResultCommitment(1, changed); err == nil {
		t.Fatal("accepted result data inconsistent with the QBTC success format")
	}
	for _, result := range []*abci.ExecTxResult{nil, {Code: 1}, {GasUsed: 1}, {Log: "unexpected"}} {
		if _, err := ResultCommitment(1, []*abci.ExecTxResult{result}); err == nil {
			t.Fatalf("accepted unexpected result: %+v", result)
		}
	}
	if _, err := ResultCommitment(2, []*abci.ExecTxResult{{}}); err == nil {
		t.Fatal("accepted wrong transaction result count")
	}
}
