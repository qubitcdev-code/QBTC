package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

const walletKeyPrefix = "QBTC-TEST-WALLET-v1\x00"

func provisionWallet(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("wallet-init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("wallet", "", "private test wallet path")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("wallet-init requires --wallet PATH")
	}

	var seed [mldsa65.SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return fmt.Errorf("generate test wallet seed: %w", err)
	}
	public, _ := mldsa65.NewKeyFromSeed(&seed)
	var packed [mldsa65.PublicKeySize]byte
	public.Pack(&packed)
	owner := utxo.OwnerID(packed)
	if err := publishPrivateFile(*path, append([]byte(walletKeyPrefix), seed[:]...)); errors.Is(err, os.ErrExist) {
		return errors.New("wallet file already exists. Preserve its original key")
	} else if err != nil {
		return fmt.Errorf("persist test wallet: %w", err)
	}
	return json.NewEncoder(stdout).Encode(struct {
		OwnerID string `json:"owner_id"`
	}{OwnerID: hex.EncodeToString(owner[:])})
}

func loadWallet(path string) (*mldsa65.PublicKey, *mldsa65.PrivateKey, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read test wallet: %w", err)
	}
	if info.Size() != int64(len(walletKeyPrefix)+mldsa65.SeedSize) {
		return nil, nil, errors.New("invalid test wallet size")
	}
	raw, err := readPrivateFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read test wallet: %w", err)
	}
	seed, ok := bytes.CutPrefix(raw, []byte(walletKeyPrefix))
	if !ok || len(seed) != mldsa65.SeedSize {
		return nil, nil, errors.New("invalid test wallet format")
	}
	public, private := mldsa65.NewKeyFromSeed((*[mldsa65.SeedSize]byte)(seed))
	return public, private, nil
}
