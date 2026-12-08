package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"

	"github.com/qubitcdev-code/QBTC/devnet"
)

func verifySnapshot(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("verify-snapshot", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("manifest", "", "trusted QBTC genesis manifest")
	endpoint := flags.String("rpc", defaultRPC, "CometBFT RPC endpoint")
	snapshotPath := flags.String("snapshot", "", "complete UTXO snapshot JSON file")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *path == "" || *snapshotPath == "" || flags.NArg() != 0 {
		return errors.New("verify-snapshot requires --manifest PATH and --snapshot PATH")
	}
	file, err := os.Open(*snapshotPath)
	if err != nil {
		return fmt.Errorf("open state snapshot: %w", err)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, rpcResponseLimit+1))
	if err != nil || len(raw) > rpcResponseLimit {
		return errors.New("state snapshot must be readable and at most 8 MiB")
	}
	snapshot, err := devnet.ParseSnapshot(raw)
	if err != nil {
		return err
	}
	if snapshot.ExecutionHeight < 1 || snapshot.ExecutionHeight >= math.MaxInt64 {
		return errors.New("snapshot height must be positive and have a signed successor")
	}
	manifest, client, err := verificationSource(*path, *endpoint)
	if err != nil {
		return err
	}
	height, nextHeight := int64(snapshot.ExecutionHeight), int64(snapshot.ExecutionHeight)+1
	current, err := client.Commit(ctx, &height)
	if err != nil {
		return fmt.Errorf("read snapshot height %d commit: %w", height, err)
	}
	next, err := client.Commit(ctx, &nextHeight)
	if err != nil {
		return fmt.Errorf("read signed successor at height %d: %w", nextHeight, err)
	}
	block, err := client.Block(ctx, &height)
	if err != nil {
		return fmt.Errorf("read snapshot height %d block: %w", height, err)
	}
	results, err := client.BlockResults(ctx, &height)
	if err != nil {
		return fmt.Errorf("read snapshot height %d results: %w", height, err)
	}
	report, err := devnet.NewVerifier(manifest).VerifySnapshot(snapshot, block.Block, &current.SignedHeader, &next.SignedHeader, results)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(struct {
		ChainID      string `json:"chain_id"`
		Height       uint64 `json:"execution_height"`
		BlockHash    string `json:"block_hash"`
		AppHash      string `json:"app_hash"`
		ResultsHash  string `json:"results_hash"`
		BurnedFees   string `json:"burned_fees"`
		UnspentCount int    `json:"unspent_count"`
	}{
		ChainID: manifest.ChainID(), Height: report.State.Height,
		BlockHash: hex.EncodeToString(report.State.LastBlockHash[:]),
		AppHash:   hex.EncodeToString(report.State.AppHash[:]), ResultsHash: hex.EncodeToString(report.ResultsHash),
		BurnedFees: strconv.FormatUint(report.State.BurnedFees, 10), UnspentCount: len(report.State.UTXOs),
	})
}
