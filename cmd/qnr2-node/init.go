package main

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	ed "github.com/cometbft/cometbft/crypto/ed25519"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/privval"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

const validators = 4

type identity struct {
	Validator string
	Chain     string
	Index     int
	Peers     [validators + 1]string
	Port      int
	Retention string `json:",omitempty"`
}

func (id identity) valid() bool {
	if id.Retention != "" && (id.Retention != compactProfile || id.Index == validators) {
		return false
	}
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

	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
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

func createWallet(path string) (utxo.Hash, error) {
	var seed [mldsa65.SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return utxo.Hash{}, err
	}
	pk, _ := mldsa65.NewKeyFromSeed(&seed)
	var packed [mldsa65.PublicKeySize]byte
	pk.Pack(&packed)
	if err := writeNew(path, seed[:]); err != nil {
		return utxo.Hash{}, err
	}
	return utxo.OwnerID(packed), nil
}

// Wallet numbers follow the canonical voting order, independent of node directories.
func createManifest(root string, keys [validators]ml.PubKey, grants int) ([]byte, error) {
	slices.SortFunc(keys[:], func(a, b ml.PubKey) int {
		return bytes.Compare(a.Address(), b.Address())
	})
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	raw := append([]byte("QNR2"), nonce[:]...)
	raw = le.AppendUint64(raw, uint64(time.Now().UTC().Unix()))
	var grantOwner utxo.Hash
	for i, key := range keys {
		owner, err := createWallet(filepath.Join(root, fmt.Sprintf("slot%d.seed", i)))
		if err != nil {
			return nil, err
		}
		if i == 0 {
			grantOwner = owner
		}
		raw = append(raw, key.Bytes()...)
		raw = le.AppendUint64(raw, 1)
		raw = append(raw, owner[:]...)
	}
	return appendMiningGrants(raw, grantOwner, grants), nil
}

// Split the fixed supply using integer atoms. A single grant exceeds uint64.
// Convert the quotient and the final share to little-endian 128-bit amounts.
func appendMiningGrants(raw []byte, owner utxo.Hash, count int) []byte {
	le := binary.LittleEndian
	raw = le.AppendUint32(raw, uint32(count))
	total := new(big.Int).Mul(big.NewInt(100), big.NewInt(utxo.AtomicUnitsPerQBTC))
	share, remainder := new(big.Int).QuoRem(total, big.NewInt(int64(count)), new(big.Int))
	var amount [16]byte
	share.FillBytes(amount[:])
	slices.Reverse(amount[:])
	for i := range count {
		if i == count-1 {
			share.Add(share, remainder).FillBytes(amount[:])
			slices.Reverse(amount[:])
		}
		raw = append(raw, byte(issuance.Mining))
		raw = append(raw, amount[:]...)
		raw = append(raw, owner[:]...)
		raw = le.AppendUint64(raw, 1)
	}
	return raw
}

func initialize(root string, port, grants int, compact bool) (string, error) {
	return initializeStorage(root, port, grants, compact, false, false)
}

type storageProfile struct {
	resident, packed, heightJournal bool
}

func initializeStorage(root string, port, grants int, compact, resident, packed bool) (string, error) {
	return initializeProfile(root, port, grants, compact, storageProfile{resident: resident, packed: packed})
}

// Creation is exclusive. A failed attempt is never resumed or overwritten.
// Database markers select the index and journal on every subsequent open.
func initializeProfile(root string, port, grants int, compact bool, profile storageProfile) (string, error) {
	if profile.heightJournal && (!profile.resident || !profile.packed) {
		return "", errors.New("--height-journal requires --resident-index and --packed-journal")
	}
	if root == "" || port < 1024 || port > 65526 {
		return "", errors.New("init requires a new root and port base 1024..65526")
	}
	if grants < 1 || grants > 4096 {
		return "", errors.New("bench-grants must be between 1 and 4096")
	}
	var err error
	if err = os.Mkdir(root, 0700); err != nil {
		return "", err
	}
	var homes [validators + 1]string
	id := identity{Port: port}
	var keys [validators + 1]string
	var members [validators]ml.PubKey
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
			raw, err := hex.DecodeString(pub)
			if err != nil {
				return "", err
			}
			members[i], err = ml.NewPubKeyFromBytes(raw)
			if err != nil {
				return "", err
			}
		}
	}
	coordinator := filepath.Join(root, "coordinator")
	if err = os.Mkdir(coordinator, 0700); err != nil {
		return "", err
	}
	manifest, err := createManifest(coordinator, members, grants)
	if err != nil {
		return "", err
	}
	doc, err := qledger.EngineGenesis(manifest)
	if err != nil {
		return "", err
	}
	if err = writeNew(filepath.Join(coordinator, "manifest.bin"), manifest); err != nil {
		return "", err
	}
	if err = save(filepath.Join(coordinator, "genesis.json"), doc); err != nil {
		return "", err
	}
	if err = cometnode.SyncDirectory(coordinator); err != nil {
		return "", err
	}
	id.Chain = doc.ChainID
	if !id.valid() {
		return "", errors.New("invalid generated QNR2 identities")
	}

	create := qledger.Open
	if profile.heightJournal {
		create = qledger.CreateHeightJournal
	} else if profile.packed {
		create = func(path string, m []byte) (*qledger.Store, error) {
			return qledger.CreatePacked(path, m, profile.resident)
		}
	} else if profile.resident {
		create = qledger.CreateResident
	}
	for _, home := range homes {
		config := filepath.Join(home, "config")
		if err = save(filepath.Join(config, "genesis.json"), doc); err != nil {
			return "", err
		}
		if err = cometnode.SyncDirectory(config); err != nil {
			return "", err
		}
		ledger, err := create(filepath.Join(home, "data", "qnr2.db"), manifest)
		if err != nil {
			return "", err
		}
		if ledger.ResidentIndex() != profile.resident || ledger.PackedJournal() != profile.packed || ledger.HeightJournal() != profile.heightJournal {
			return "", errors.Join(errors.New("unexpected ledger storage profile"), ledger.Close())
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
		id.Retention = ""
		if compact && i < validators {
			id.Retention = compactProfile
			dir := filepath.Join(home, "data")
			if err = writeNew(filepath.Join(dir, retentionFile), id.retentionMarker()); err != nil {
				return "", err
			}
			if err = cometnode.SyncDirectory(dir); err != nil {
				return "", err
			}
		}
		data, err := json.Marshal(id)
		if err != nil {
			return "", err
		}
		if err = writeNew(filepath.Join(home, "qnr2.json"), data); err != nil {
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
