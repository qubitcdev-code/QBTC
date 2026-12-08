package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/crypto"
	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/libs/protoio"
	"github.com/cometbft/cometbft/privval"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/types"
	"github.com/gowebpki/jcs"
)

const (
	signerDirectory = "validator"
	signerKeyFile   = "key.json"
	signerStateFile = "state.json"

	// These steps match the CometBFT v0.40.1 FilePV signing state.
	stepProposal  = 1
	stepPrevote   = 2
	stepPrecommit = 3
)

type validatorEntry struct {
	PublicKey string `json:"public_key"`
	Power     int    `json:"power"`
}

func provisionValidator(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("validator-init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	home := flags.String("home", "", "validator node home")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *home == "" || flags.NArg() != 0 {
		return errors.New("validator-init requires --home PATH")
	}

	config := cfg.DefaultConfig().SetRoot(*home)
	if err := os.MkdirAll(filepath.Dir(config.NodeKeyFile()), 0700); err != nil {
		return fmt.Errorf("create node config directory: %w", err)
	}
	signerDir := filepath.Join(*home, signerDirectory)
	if err := os.Mkdir(signerDir, 0700); errors.Is(err, os.ErrExist) {
		return errors.New("validator signer directory already exists; preserve its original key and state")
	} else if err != nil {
		return fmt.Errorf("create validator signer directory: %w", err)
	}
	peerKey, err := loadNodeKey(config.NodeKeyFile())
	if err != nil {
		return fmt.Errorf("prepare validator P2P identity: %w", err)
	}
	privateKey, err := cometml.GenPrivKey()
	if err != nil {
		return fmt.Errorf("generate ML-DSA-65 key: %w", err)
	}
	keyPath := filepath.Join(signerDir, signerKeyFile)
	statePath := filepath.Join(signerDir, signerStateFile)
	signer := privval.NewFilePV(privateKey, keyPath, statePath)
	state, err := cmtjson.MarshalIndent(signer.LastSignState, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal initial signing state: %w", err)
	}
	key, err := cmtjson.MarshalIndent(signer.Key, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal validator key: %w", err)
	}
	// Install the key last. A partial provisioning attempt leaves the home
	// unavailable to the signer and cannot be retried over the stored files.
	if err := publishPrivateFile(statePath, state); err != nil {
		return fmt.Errorf("persist initial signing state: %w", err)
	}
	if err := publishPrivateFile(keyPath, key); err != nil {
		return fmt.Errorf("persist validator key: %w", err)
	}
	if err := syncDirectory(*home); err != nil {
		return fmt.Errorf("sync validator home: %w", err)
	}

	output := struct {
		NodeID    string         `json:"node_id"`
		Validator validatorEntry `json:"validator"`
	}{
		NodeID:    string(peerKey.ID()),
		Validator: validatorEntry{PublicKey: hex.EncodeToString(signer.Key.PubKey.Bytes()), Power: 1},
	}
	return json.NewEncoder(stdout).Encode(output)
}

// publishPrivateFile installs synced data without replacing an existing file.
func publishPrivateFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".qbtc-key-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Link(file.Name(), path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func nodeSigner(home string, doc *types.GenesisDoc, peerKey crypto.PubKey, validatorMode bool) (types.PrivValidator, string, error) {
	if validatorMode {
		signer, err := loadValidatorSigner(home, doc)
		return signer, "validator", err
	}
	for _, validator := range doc.Validators {
		if bytes.Equal(peerKey.Address(), validator.Address) {
			return nil, "", errors.New("observer identity matches a genesis validator address")
		}
	}
	return observerIdentity{peerKey}, "observer", nil
}

func loadValidatorSigner(home string, doc *types.GenesisDoc) (*validatorSigner, error) {
	dir := filepath.Join(home, signerDirectory)
	keyPath, statePath := filepath.Join(dir, signerKeyFile), filepath.Join(dir, signerStateFile)
	raw, err := readPrivateFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read validator key: %w", err)
	}
	var stored privval.FilePVKey
	if err := cmtjson.Unmarshal(raw, &stored); err != nil {
		return nil, errors.New("decode validator key")
	}
	private, ok := stored.PrivKey.(cometml.PrivKey)
	if !ok || len(private.Bytes()) != cometml.PrivKeySize {
		return nil, errors.New("validator requires a valid ML-DSA-65 key")
	}
	public := private.PubKey()
	if stored.PubKey == nil || !public.Equals(stored.PubKey) || !bytes.Equal(public.Address(), stored.Address) {
		return nil, errors.New("validator key and public identity disagree")
	}
	inGenesis := false
	for _, member := range doc.Validators {
		if public.Equals(member.PubKey) {
			inGenesis = true
			break
		}
	}
	if !inGenesis {
		return nil, errors.New("validator key is absent from the genesis set")
	}
	raw, err = readPrivateFile(statePath)
	if err != nil {
		return nil, fmt.Errorf("read validator signing state: %w", err)
	}
	state, err := decodeSigningState(raw, public, doc.ChainID)
	if err != nil {
		return nil, err
	}
	pv := privval.NewFilePV(private, keyPath, statePath)
	// Keep FilePV's private file path from its constructor.
	pv.LastSignState.Height = state.Height
	pv.LastSignState.Round = state.Round
	pv.LastSignState.Step = state.Step
	pv.LastSignState.Signature = state.Signature
	pv.LastSignState.SignBytes = state.SignBytes
	if err := syncDirectory(dir); err != nil {
		return nil, fmt.Errorf("sync validator signing state: %w", err)
	}
	if err := syncDirectory(home); err != nil {
		return nil, fmt.Errorf("sync validator home: %w", err)
	}
	return &validatorSigner{pv: pv, chainID: doc.ChainID, dir: dir}, nil
}

func readPrivateFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("%s must be a private regular file", filepath.Base(path))
	}
	return os.ReadFile(path)
}

func decodeSigningState(raw []byte, public crypto.PubKey, chainID string) (privval.FilePVLastSignState, error) {
	var state privval.FilePVLastSignState
	if _, err := jcs.Transform(raw); err != nil {
		return state, errors.New("invalid validator signing state JSON")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return state, errors.New("invalid validator signing state object")
	}
	for _, name := range []string{"height", "round", "step"} {
		if value := bytes.TrimSpace(fields[name]); len(value) == 0 || bytes.Equal(value, []byte("null")) {
			return state, fmt.Errorf("validator signing state is missing %s", name)
		}
	}
	if err := cmtjson.Unmarshal(raw, &state); err != nil {
		return state, errors.New("decode validator signing state")
	}
	if len(fields) == 3 && state.Height == 0 && state.Round == 0 && state.Step == 0 {
		return state, nil
	}
	if len(fields) != 5 || state.Height < 1 || state.Round < 0 || len(state.SignBytes) == 0 ||
		len(state.Signature) != cometml.SignatureSize || !public.VerifySignature(state.SignBytes, state.Signature) {
		return state, errors.New("invalid saved validator signature or position")
	}

	switch state.Step {
	case stepProposal:
		var p cmtproto.CanonicalProposal
		if err := protoio.UnmarshalDelimited(state.SignBytes, &p); err == nil &&
			p.Type == cmtproto.ProposalType && p.Height == state.Height && p.Round == int64(state.Round) && p.ChainID == chainID {
			return state, nil
		}
	case stepPrevote, stepPrecommit:
		var v cmtproto.CanonicalVote
		want := cmtproto.PrevoteType
		if state.Step == stepPrecommit {
			want = cmtproto.PrecommitType
		}
		if err := protoio.UnmarshalDelimited(state.SignBytes, &v); err == nil &&
			v.Type == want && v.Height == state.Height && v.Round == int64(state.Round) && v.ChainID == chainID {
			return state, nil
		}
	}
	return state, errors.New("saved validator signature does not match the chain or signing position")
}

// validatorSigner serializes FilePV calls and syncs its state directory before
// exposing the signed message to CometBFT.
type validatorSigner struct {
	pv      *privval.FilePV
	chainID string
	dir     string

	mu      sync.Mutex
	failure error
}

func (s *validatorSigner) GetPubKey() (crypto.PubKey, error) { return s.pv.GetPubKey() }

func (s *validatorSigner) SignVote(chainID string, vote *cmtproto.Vote) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkChain(chainID); err != nil {
		return err
	}
	signed := *vote
	if err := s.pv.SignVote(chainID, &signed); err != nil {
		return err
	}
	if err := s.sync(); err != nil {
		return err
	}
	*vote = signed
	return nil
}

func (s *validatorSigner) SignProposal(chainID string, proposal *cmtproto.Proposal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkChain(chainID); err != nil {
		return err
	}
	signed := *proposal
	if err := s.pv.SignProposal(chainID, &signed); err != nil {
		return err
	}
	if err := s.sync(); err != nil {
		return err
	}
	*proposal = signed
	return nil
}

func (s *validatorSigner) checkChain(chainID string) error {
	if chainID != s.chainID {
		return errors.New("validator signer is bound to a different chain")
	}
	return s.failure
}

func (s *validatorSigner) sync() error {
	if err := syncDirectory(s.dir); err != nil {
		s.failure = fmt.Errorf("validator signing state could not be synchronized: %w", err)
	}
	return s.failure
}
