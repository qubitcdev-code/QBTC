package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmtversion "github.com/cometbft/cometbft/proto/tendermint/version"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	"github.com/cometbft/cometbft/version"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

func TestCommitReportAuthenticatesBeforeMeasuring(t *testing.T) {
	path := filepath.Join("..", "..", "genesis", "testdata", "devnet-v0.1.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := genesis.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	doc := manifest.CometGenesis()
	members := make([]*types.Validator, 0, len(doc.Validators))
	for _, member := range doc.Validators {
		members = append(members, types.NewValidator(member.PubKey, member.Power))
	}
	set := types.NewValidatorSet(members)
	keys := make(map[string]cometml.PrivKey)
	// These disposable seeds belong to the checked-in devnet fixture.
	for value := byte(0xa1); value <= 0xa4; value++ {
		seed := [32]byte{value}
		key, err := cometml.GenPrivKeyFromSeed(seed[:])
		if err != nil {
			t.Fatal(err)
		}
		keys[string(key.PubKey().Address())] = key
	}

	header := &types.Header{
		Version: cmtversion.Consensus{Block: version.BlockProtocol, App: utxo.AppVersion},
		ChainID: doc.ChainID, Height: 7, Time: time.Unix(123, 0).UTC(), ProposerAddress: set.Validators[0].Address,
		ValidatorsHash: set.Hash(), NextValidatorsHash: set.Hash(),
	}
	parts := sha256.Sum256([]byte("disposable metrics fixture"))
	commit := &types.Commit{Height: header.Height, BlockID: types.BlockID{
		Hash: header.Hash(), PartSetHeader: types.PartSetHeader{Total: 1, Hash: parts[:]},
	}, Signatures: make([]types.CommitSig, len(members))}
	for i, member := range set.Validators {
		if i == len(members)-1 {
			commit.Signatures[i] = types.NewCommitSigAbsent()
			continue
		}
		commit.Signatures[i] = types.CommitSig{
			BlockIDFlag: types.BlockIDFlagCommit, ValidatorAddress: member.Address, Timestamp: header.Time,
		}
		signature, err := keys[string(member.Address)].Sign(commit.VoteSignBytes(header.ChainID, int32(i)))
		if err != nil {
			t.Fatal(err)
		}
		commit.Signatures[i].Signature = signature
	}
	capture := func() *bytes.Reader {
		t.Helper()
		raw, err := cmtjson.Marshal(ctypes.ResultCommit{
			SignedHeader: types.SignedHeader{Header: header, Commit: commit},
		})
		if err != nil {
			t.Fatal(err)
		}
		envelope := []byte(`{"jsonrpc":"2.0","result":`)
		envelope = append(envelope, raw...)
		return bytes.NewReader(append(envelope, '}'))
	}
	args := []string{"--manifest", path, "--height", "7", "--samples", "3"}
	var output bytes.Buffer
	if err := run(args, capture(), &output); err != nil {
		t.Fatal(err)
	}
	var report struct {
		CommitBytes int   `json:"commit_protobuf_bytes"`
		BlockVotes  int   `json:"block_votes"`
		AbsentVotes int   `json:"absent_votes"`
		Samples     int   `json:"samples"`
		Minimum     int64 `json:"minimum_ns"`
		Median      int64 `json:"median_ns"`
		P95         int64 `json:"p95_ns"`
		Maximum     int64 `json:"maximum_ns"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.CommitBytes != commit.ToProto().Size() || report.BlockVotes != 3 || report.AbsentVotes != 1 ||
		report.Samples != 3 || report.Minimum < 0 || report.Minimum > report.Median ||
		report.Median > report.P95 || report.P95 > report.Maximum {
		t.Fatalf("unexpected commit report: %s", output.Bytes())
	}
	output.Reset()
	if err := run([]string{"--manifest", path, "--height", "8"}, capture(), &output); err == nil || output.Len() != 0 {
		t.Fatalf("commit at wrong height produced statistics: %v, %q", err, output.Bytes())
	}
	commit.Signatures[0].Signature[0] ^= 1
	if err := run(args, capture(), &output); err == nil || output.Len() != 0 {
		t.Fatalf("modified signature produced statistics: %v, %q", err, output.Bytes())
	}
	if err := run(args, strings.NewReader(`{"result":null}`), &output); err == nil || output.Len() != 0 {
		t.Fatalf("null capture produced statistics: %v, %q", err, output.Bytes())
	}
}
