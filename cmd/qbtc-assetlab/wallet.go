package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"path/filepath"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
)

const walletTag = "QAL1-LOCAL-WALLET-v1\x00"

func walletIdentity(seed *[mldsa65.SeedSize]byte) (utxo.Hash, *mldsa65.PrivateKey) {
	pub, priv := mldsa65.NewKeyFromSeed(seed)
	var packed [mldsa65.PublicKeySize]byte
	pub.Pack(&packed)
	return utxo.OwnerID(packed), priv
}

func walletInit(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("wallet-init", flag.ContinueOnError)
	opt := flags.Bool("experimental", false, "enable disposable QAL1 wallet")
	path := flags.String("wallet", "", "new private lab wallet file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !*opt || *path == "" || flags.NArg() != 0 {
		return errors.New("wallet-init requires --experimental --wallet PATH")
	}
	var seed [mldsa65.SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return err
	}
	owner, _ := walletIdentity(&seed)
	if err := writeNew(*path, append([]byte(walletTag), seed[:]...)); err != nil {
		return err
	}
	if err := cometnode.SyncDirectory(filepath.Dir(*path)); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{"owner_id": hex.EncodeToString(owner[:])})
}

func loadWallet(path string) (utxo.Hash, *mldsa65.PrivateKey, error) {
	raw, err := cometnode.ReadPrivateFile(path)
	if err != nil {
		return utxo.Hash{}, nil, err
	}
	seed, ok := bytes.CutPrefix(raw, []byte(walletTag))
	if !ok || len(seed) != mldsa65.SeedSize {
		return utxo.Hash{}, nil, errors.New("expected a private QAL1 wallet")
	}
	owner, key := walletIdentity((*[mldsa65.SeedSize]byte)(seed))
	return owner, key, nil
}
