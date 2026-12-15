package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/cometbft/cometbft/crypto"
	pb "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
)

type observer struct{ peer crypto.PubKey }

func (o observer) GetPubKey() (crypto.PubKey, error) { return o.peer, nil }
func (observer) SignVote(string, *pb.Vote) error     { return errors.New("observer cannot vote") }
func (observer) SignProposal(string, *pb.Proposal) error {
	return errors.New("observer cannot propose")
}

type positioned interface {
	types.PrivValidator
	Position() (int64, int32, int8)
}

// A separate durable floor detects rollback of the individual FilePV state.
// It does not protect against cloning or reverting a complete home.
type guardedSigner struct {
	positioned
	mu   sync.Mutex
	home string
	err  error
}

func (s *guardedSigner) position() [3]int64 {
	h, r, step := s.Position()
	return [3]int64{h, int64(r), int64(step)}
}

func loadSigner(home string, id identity, doc *types.GenesisDoc, peer crypto.PubKey) (types.PrivValidator, error) {
	dir := filepath.Join(home, "validator")
	if id.Index == validators {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) || id.Validator != "" {
			return nil, errors.New("unexpected observer signer")
		}
		for _, v := range doc.Validators {
			if bytes.Equal(v.Address, peer.Address()) {
				return nil, errors.New("observer matches validator")
			}
		}
		return observer{peer}, nil
	}
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	pv, err := cometnode.LoadValidatorSigner(home, doc)
	if err != nil {
		return nil, err
	}
	key, err := pv.GetPubKey()
	if err != nil || hex.EncodeToString(key.Bytes()) != id.Validator {
		return nil, errors.New("wrong validator identity")
	}
	s := &guardedSigner{positioned: pv, home: home}
	var floor [3]int64
	if err = readRecord(filepath.Join(home, "position.json"), &floor); err != nil {
		return nil, err
	}
	current := s.position()
	if floor[0] < 0 || floor[1] < 0 || floor[2] < 0 || floor[2] > 3 || slices.Compare(current[:], floor[:]) < 0 {
		return nil, errors.New("invalid or regressed validator position")
	}
	// A crash can leave the signed state one write ahead of the floor.
	if current != floor {
		if err = s.persist(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *guardedSigner) persist() error {
	raw, err := json.Marshal(s.position())
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.home, ".position-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err = f.Write(raw); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(s.home, "position.json")); err != nil {
		return err
	}
	return cometnode.SyncDirectory(s.home)
}
func (s *guardedSigner) sign(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if err := fn(); err != nil {
		return err
	}
	s.err = s.persist()
	return s.err
}
func (s *guardedSigner) SignVote(chain string, v *pb.Vote) error {
	signed := *v
	if err := s.sign(func() error { return s.positioned.SignVote(chain, &signed) }); err != nil {
		return err
	}
	*v = signed
	return nil
}
func (s *guardedSigner) SignProposal(chain string, p *pb.Proposal) error {
	signed := *p
	if err := s.sign(func() error { return s.positioned.SignProposal(chain, &signed) }); err != nil {
		return err
	}
	*p = signed
	return nil
}
