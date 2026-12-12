package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/types"
)

func testValidator(t *testing.T) (string, *types.GenesisDoc) {
	t.Helper()
	home := t.TempDir()
	var output bytes.Buffer
	if err := run(t.Context(), []string{"validator-init", "--home", home}, nil, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	var published struct {
		NodeID    string         `json:"node_id"`
		Validator validatorEntry `json:"validator"`
	}
	decoder := json.NewDecoder(&output)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&published); err != nil || len(published.NodeID) != 40 || published.Validator.Power != 1 {
		t.Fatalf("invalid public identity: %v", err)
	}
	raw, err := hex.DecodeString(published.Validator.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := cometml.NewPubKeyFromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	doc := &types.GenesisDoc{ChainID: "qbtc-signer-test", Validators: []types.GenesisValidator{
		{Address: pub.Address(), PubKey: pub, Power: 1},
	}}
	return home, doc
}

func TestValidatorProvisioningNeverOverwrites(t *testing.T) {
	home, _ := testValidator(t)
	dir := filepath.Join(home, signerDirectory)
	keyPath, statePath := filepath.Join(dir, signerKeyFile), filepath.Join(dir, signerStateFile)
	key, err := readPrivateFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	state, err := readPrivateFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{keyPath, statePath, filepath.Join(home, "config", "node_key.json")} {
		if _, err := readPrivateFile(path); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"validator-init", "--home", home}
	if err := run(t.Context(), args, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("validator initialization replaced a provisioned identity")
	}
	if raw, err := readPrivateFile(statePath); err != nil || !bytes.Equal(raw, state) {
		t.Fatalf("existing signing state was changed: %v", err)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), args, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("validator initialization recreated a missing signing state")
	}
	if raw, err := readPrivateFile(keyPath); err != nil || !bytes.Equal(raw, key) {
		t.Fatalf("existing validator key was changed: %v", err)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("partial signer was replaced: %v", err)
	}
}

func TestValidatorRejectsWrongKeyAndMissingState(t *testing.T) {
	home, doc := testValidator(t)
	unrelated, err := cometml.GenPrivKey()
	if err != nil {
		t.Fatal(err)
	}
	other := *doc
	other.Validators = []types.GenesisValidator{{PubKey: unrelated.PubKey(), Power: 1}}
	if _, err := loadValidatorSigner(home, &other); err == nil || !strings.Contains(err.Error(), "absent from the genesis set") {
		t.Fatalf("validator accepted an unrelated genesis: %v", err)
	}

	statePath := filepath.Join(home, signerDirectory, signerStateFile)
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if _, err := loadValidatorSigner(home, doc); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validator accepted missing signing state: %v", err)
	}
	if err := os.WriteFile(statePath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadValidatorSigner(home, doc); err == nil || !strings.Contains(err.Error(), "missing height") {
		t.Fatalf("validator accepted an incomplete signing state: %v", err)
	}
}

func TestValidatorRejectsConflictingVoteAfterReopen(t *testing.T) {
	home, doc := testValidator(t)
	signer, err := loadValidatorSigner(home, doc)
	if err != nil {
		t.Fatal(err)
	}
	vote := cmtproto.Vote{Type: cmtproto.PrevoteType, Height: 7, Round: 1, Timestamp: time.Unix(100, 0).UTC()}
	if err := signer.SignVote(doc.ChainID, &vote); err != nil {
		t.Fatal(err)
	}
	if !doc.Validators[0].PubKey.VerifySignature(types.VoteSignBytes(doc.ChainID, &vote), vote.Signature) {
		t.Fatal("validator produced an invalid signature")
	}
	reopened, err := loadValidatorSigner(home, doc)
	if err != nil {
		t.Fatal(err)
	}
	if height, round, step := reopened.Position(); height != vote.Height || round != vote.Round || step != 2 {
		t.Fatalf("unexpected restored prevote position: %d/%d/%d", height, round, step)
	}
	retry := vote
	retry.Signature = nil
	if err := reopened.SignVote(doc.ChainID, &retry); err != nil || !bytes.Equal(retry.Signature, vote.Signature) {
		t.Fatalf("reopened validator failed to reuse the saved signature: %v", err)
	}
	conflict := vote
	conflict.Signature = nil
	conflict.BlockID = cmtproto.BlockID{
		Hash:          bytes.Repeat([]byte{1}, 32),
		PartSetHeader: cmtproto.PartSetHeader{Total: 1, Hash: bytes.Repeat([]byte{2}, 32)},
	}
	if err := reopened.SignVote(doc.ChainID, &conflict); err == nil || len(conflict.Signature) != 0 {
		t.Fatalf("reopened validator exposed a conflicting vote signature: %v", err)
	}
	other := *doc
	other.ChainID = "qbtc-unrelated-test"
	if _, err := loadValidatorSigner(home, &other); err == nil {
		t.Fatal("validator accepted signing state from another chain")
	}
}

func TestValidatorWithholdsSignatureOnSyncError(t *testing.T) {
	home, doc := testValidator(t)
	signer, err := loadValidatorSigner(home, doc)
	if err != nil {
		t.Fatal(err)
	}
	vote := cmtproto.Vote{Type: cmtproto.PrevoteType, Height: 1, Timestamp: time.Unix(100, 0).UTC()}
	if err := signer.SignVote(doc.ChainID, &vote); err != nil {
		t.Fatal(err)
	}
	// FilePV reuses the signature on an exact retry. Move the fixture directory
	// to fail the sync after signing without interfering with FilePV's write.
	vote.Signature = nil
	dir, moved := filepath.Join(home, signerDirectory), filepath.Join(home, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := signer.SignVote(doc.ChainID, &vote); err == nil || len(vote.Signature) != 0 {
		t.Fatalf("validator released a signature despite a sync error: %v", err)
	}
	if err := os.Rename(moved, dir); err != nil {
		t.Fatal(err)
	}
	if err := signer.SignVote(doc.ChainID, &vote); err == nil || len(vote.Signature) != 0 {
		t.Fatalf("validator continued after an uncertain sync: %v", err)
	}
}

func TestValidatorRestoresSignedProposal(t *testing.T) {
	home, doc := testValidator(t)
	signer, err := loadValidatorSigner(home, doc)
	if err != nil {
		t.Fatal(err)
	}
	proposal := cmtproto.Proposal{
		Type: cmtproto.ProposalType, Height: 3, Round: 2, PolRound: -1, Timestamp: time.Unix(100, 0).UTC(),
	}
	if err := signer.SignProposal(doc.ChainID, &proposal); err != nil {
		t.Fatal(err)
	}
	if !doc.Validators[0].PubKey.VerifySignature(types.ProposalSignBytes(doc.ChainID, &proposal), proposal.Signature) {
		t.Fatal("validator produced an invalid proposal signature")
	}
	reopened, err := loadValidatorSigner(home, doc)
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(proposal.Signature)
	proposal.Signature = nil
	if err := reopened.SignProposal(doc.ChainID, &proposal); err != nil || !bytes.Equal(proposal.Signature, original) {
		t.Fatalf("reopened validator failed to reuse the proposal signature: %v", err)
	}
}
