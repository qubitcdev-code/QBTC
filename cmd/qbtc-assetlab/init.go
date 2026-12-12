package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	ed "github.com/cometbft/cometbft/crypto/ed25519"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/privval"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
)

const validators = 4

type identity struct {
	Validator string
	Chain     string
	Index     int
	Peers     [validators + 1]string
	Port      int
}

func (id identity) valid() bool {
	if id.Port < 1024 || id.Port > 65526 || id.Index < 0 || id.Index > validators {
		return false
	}
	seen := map[string]bool{}
	for _, peer := range id.Peers {
		raw, err := hex.DecodeString(peer)
		if err != nil || len(raw) != 20 || seen[peer] || hex.EncodeToString(raw) != peer {
			return false
		}
		seen[peer] = true
	}
	return true
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func save(path string, v any) error {
	raw, err := cmtjson.Marshal(v)
	if err != nil {
		return err
	}
	return writeNew(path, raw)
}

func newValidator(home string) (string, error) {
	dir := filepath.Join(home, "validator")
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	key, err := ml.GenPrivKey()
	if err != nil {
		return "", err
	}
	keyPath, statePath := filepath.Join(dir, "key.json"), filepath.Join(dir, "state.json")
	pv := privval.NewFilePV(key, keyPath, statePath)
	if err = save(statePath, pv.LastSignState); err != nil {
		return "", err
	}
	if err = save(keyPath, pv.Key); err != nil {
		return "", err
	}
	if err = cometnode.SyncDirectory(dir); err != nil {
		return "", err
	}
	if err = writeNew(filepath.Join(home, "position.json"), []byte("[0,0,0]")); err != nil {
		return "", err
	}
	return hex.EncodeToString(key.PubKey().Bytes()), nil
}

type member struct {
	PublicKey string `json:"public_key"`
	Power     int    `json:"power"`
}

func manifest(owners []string, members []member) (*assetlab.Manifest, error) {
	params := types.DefaultConsensusParams()
	params.Block.MaxBytes = 2097152
	params.Evidence.MaxBytes = 262144
	params.Validator.PubKeyTypes = []string{ml.KeyType}
	params.Version.App = 2
	raw, err := cmtjson.Marshal(params)
	if err != nil {
		return nil, err
	}
	var allocations []map[string]any
	for _, owner := range owners {
		allocations = append(allocations, map[string]any{"owner_id": owner, "condition_type": 1, "amount": "100"})
	}
	wrapper := map[string]any{"experiment": "QAL1", "base": map[string]any{
		"protocol_version": 2, "initial_height": 1, "genesis_time": time.Now().UTC().Format(time.RFC3339),
		"validators": members, "consensus_params": json.RawMessage(raw),
		"allocations": allocations,
	}}
	data, err := json.Marshal(wrapper)
	if err != nil {
		return nil, err
	}
	return assetlab.ParseManifest(data)
}

// Creation is exclusive. A failed attempt is never resumed or overwritten.
func initialize(root, owner string, port int) (string, error) {
	owners := strings.Split(owner, ",")
	if root == "" || port < 1024 || port > 65526 || len(owners) > 2 || (len(owners) == 2 && owners[0] == owners[1]) {
		return "", errors.New("init requires a new root, one or two distinct owners and port base 1024..65526")
	}
	for _, id := range owners {
		raw, err := hex.DecodeString(id)
		if err != nil || len(raw) != 32 || hex.EncodeToString(raw) != id {
			return "", errors.New("owner must be lowercase 32-byte hex")
		}
	}
	var err error
	if err = os.Mkdir(root, 0700); err != nil {
		return "", err
	}
	var homes [validators + 1]string
	id := identity{Port: port}
	var keys [validators + 1]string
	var members []member
	for i := range homes {
		home := filepath.Join(root, fmt.Sprintf("node%d", i))
		homes[i] = home
		for _, dir := range []string{home, filepath.Join(home, "config"), filepath.Join(home, "data")} {
			if err = os.Mkdir(dir, 0700); err != nil {
				return "", err
			}
		}
		peer := &p2p.NodeKey{PrivKey: ed.GenPrivKey()}
		if err = save(filepath.Join(home, "config", "node_key.json"), peer); err != nil {
			return "", err
		}
		id.Peers[i] = string(peer.ID())
		if i < validators {
			pub, err := newValidator(home)
			if err != nil {
				return "", err
			}
			keys[i] = pub
			members = append(members, member{pub, 1})
		}
	}
	slices.SortFunc(members, func(a, b member) int {
		return strings.Compare(a.PublicKey, b.PublicKey)
	})
	m, err := manifest(owners, members)
	if err != nil {
		return "", err
	}
	id.Chain = m.ChainID()
	if !id.valid() {
		return "", errors.New("invalid generated QAL1 identities")
	}
	doc := m.CometGenesis()
	for _, home := range homes {
		config := filepath.Join(home, "config")
		if err = save(filepath.Join(config, "genesis.json"), doc); err != nil {
			return "", err
		}
		if err = cometnode.SyncDirectory(config); err != nil {
			return "", err
		}
		ledger, err := assetlab.Open(filepath.Join(home, "data", "qal1.db"), m.NetworkID(), m.Allocations())
		if err != nil {
			return "", err
		}
		if err = ledger.Close(); err != nil {
			return "", err
		}
		if err = cometnode.SyncDirectory(filepath.Join(home, "data")); err != nil {
			return "", err
		}
	}
	// Install identity records only after every node has its ledger and genesis.
	for i, home := range homes {
		id.Index = i
		id.Validator = keys[i]
		data, err := json.Marshal(id)
		if err != nil {
			return "", err
		}
		if err = writeNew(filepath.Join(home, "qal1.json"), data); err != nil {
			return "", err
		}
		if err = cometnode.SyncDirectory(home); err != nil {
			return "", err
		}
	}
	if err = cometnode.SyncDirectory(root); err != nil {
		return "", err
	}
	return id.Chain, cometnode.SyncDirectory(filepath.Dir(root))
}
