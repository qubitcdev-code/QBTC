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

	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/crypto"
	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/privval"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
)

const (
	signerDirectory = cometnode.SignerDirectory
	signerKeyFile   = cometnode.SignerKeyFile
	signerStateFile = cometnode.SignerStateFile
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
		return errors.New("validator signer directory already exists. Preserve its original key and state")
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

func loadValidatorSigner(home string, doc *types.GenesisDoc) (*cometnode.ValidatorSigner, error) {
	return cometnode.LoadValidatorSigner(home, doc)
}

func readPrivateFile(path string) ([]byte, error) {
	return cometnode.ReadPrivateFile(path)
}
