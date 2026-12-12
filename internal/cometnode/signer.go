package cometnode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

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
	SignerDirectory = "validator"
	SignerKeyFile   = "key.json"
	SignerStateFile = "state.json"

	// These steps match the CometBFT v0.40.1 FilePV signing state.
	stepProposal  = 1
	stepPrevote   = 2
	stepPrecommit = 3
)

// LoadValidatorSigner checks the local identity and saved signing position
// against the supplied genesis before enabling consensus signatures.
func LoadValidatorSigner(home string, doc *types.GenesisDoc) (*ValidatorSigner, error) {
	dir := filepath.Join(home, SignerDirectory)
	keyPath, statePath := filepath.Join(dir, SignerKeyFile), filepath.Join(dir, SignerStateFile)
	raw, err := ReadPrivateFile(keyPath)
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
	raw, err = ReadPrivateFile(statePath)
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
	if err := SyncDirectory(dir); err != nil {
		return nil, fmt.Errorf("sync validator signing state: %w", err)
	}
	if err := SyncDirectory(home); err != nil {
		return nil, fmt.Errorf("sync validator home: %w", err)
	}
	return &ValidatorSigner{pv: pv, chainID: doc.ChainID, dir: dir}, nil
}

// ReadPrivateFile rejects nonregular files and files accessible to other users.
func ReadPrivateFile(path string) ([]byte, error) {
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

// ValidatorSigner serializes FilePV calls and syncs its state directory before
// exposing the signed message to CometBFT.
type ValidatorSigner struct {
	pv      *privval.FilePV
	chainID string
	dir     string

	mu      sync.Mutex
	failure error
}

func (s *ValidatorSigner) GetPubKey() (crypto.PubKey, error) { return s.pv.GetPubKey() }

// Position reports the last FilePV height, round and step under the signing lock.
func (s *ValidatorSigner) Position() (int64, int32, int8) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := &s.pv.LastSignState
	return state.Height, state.Round, state.Step
}

func (s *ValidatorSigner) SignVote(chainID string, vote *cmtproto.Vote) error {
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

func (s *ValidatorSigner) SignProposal(chainID string, proposal *cmtproto.Proposal) error {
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

func (s *ValidatorSigner) checkChain(chainID string) error {
	if chainID != s.chainID {
		return errors.New("validator signer is bound to a different chain")
	}
	return s.failure
}

func (s *ValidatorSigner) sync() error {
	if err := SyncDirectory(s.dir); err != nil {
		s.failure = fmt.Errorf("validator signing state could not be synchronized: %w", err)
	}
	return s.failure
}

// SyncDirectory flushes directory entries after installing signer or node files.
func SyncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
