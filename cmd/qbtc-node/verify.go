package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	rpc "github.com/cometbft/cometbft/rpc/client/http"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/devnet"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const rpcResponseLimit = 8 * 1024 * 1024

type boundedRPCTransport struct{}

func (boundedRPCTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	response.Body = http.MaxBytesReader(nil, response.Body, rpcResponseLimit)
	return response, nil
}

func verifyHistory(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("manifest", "", "trusted QBTC genesis manifest")
	endpoint := flags.String("rpc", "http://127.0.0.1:26657", "CometBFT RPC endpoint")
	height := flags.Int64("height", 0, "application execution height")
	txHash := flags.String("tx-hash", "", "optional CometBFT transaction hash")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *path == "" || *height < 1 || *height == math.MaxInt64 || flags.NArg() != 0 {
		return errors.New("verify requires --manifest PATH and a positive --height with a signed successor")
	}
	wanted, err := hex.DecodeString(*txHash)
	if err != nil || (*txHash != "" && len(wanted) != len(utxo.Hash{})) {
		return errors.New("transaction hash must contain 64 hexadecimal digits")
	}
	remote, err := url.Parse(*endpoint)
	if err != nil || (remote.Scheme != "http" && remote.Scheme != "https") || remote.Hostname() == "" ||
		remote.User != nil || remote.RawQuery != "" || remote.Fragment != "" {
		return errors.New("RPC endpoint must be an HTTP or HTTPS URL without credentials, a query, or a fragment")
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		return fmt.Errorf("read trusted manifest: %w", err)
	}
	manifest, err := genesis.Parse(raw)
	if err != nil {
		return fmt.Errorf("validate trusted manifest: %w", err)
	}
	client, err := rpc.NewWithClient(remote.String(), "/websocket", &http.Client{
		Timeout: 15 * time.Second, Transport: boundedRPCTransport{},
	})
	if err != nil {
		return fmt.Errorf("configure RPC verifier: %w", err)
	}
	dir, err := os.MkdirTemp("", "qbtc-replay-")
	if err != nil {
		return fmt.Errorf("create verification database directory: %w", err)
	}
	defer os.RemoveAll(dir)
	report, err := devnet.Replay(ctx, client, manifest, filepath.Join(dir, "ledger.db"), *height)
	if err != nil {
		return err
	}
	if len(wanted) > 0 {
		found := false
		for _, tx := range report.Transactions {
			if bytes.Equal(tx.Hash(), wanted) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("transaction %x was not committed at height %d", wanted, *height)
		}
	}

	output := struct {
		ChainID          string `json:"chain_id"`
		Height           uint64 `json:"execution_height"`
		BlockHash        string `json:"block_hash"`
		AppHash          string `json:"app_hash"`
		ResultsHash      string `json:"results_hash"`
		BurnedFees       string `json:"burned_fees"`
		TransactionHash  string `json:"transaction_hash,omitempty"`
		TransactionCount uint32 `json:"transaction_count"`
	}{
		ChainID: manifest.ChainID(), Height: report.State.Height,
		BlockHash: hex.EncodeToString(report.State.LastBlockHash[:]),
		AppHash:   hex.EncodeToString(report.State.AppHash[:]), ResultsHash: hex.EncodeToString(report.ResultsHash),
		BurnedFees: strconv.FormatUint(report.State.BurnedFees, 10), TransactionHash: hex.EncodeToString(wanted),
		TransactionCount: report.State.TransactionCount,
	}
	return json.NewEncoder(stdout).Encode(output)
}
