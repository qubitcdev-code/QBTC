package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
)

func walletBalance(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("balance", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("manifest", "", "trusted QBTC genesis manifest")
	endpoint := flags.String("rpc", defaultRPC, "CometBFT RPC endpoint")
	height := flags.Int64("height", 0, "application execution height")
	ownerID := flags.String("owner-id", "", "public owner ID")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *path == "" || *ownerID == "" || *height < 1 || *height == math.MaxInt64 || flags.NArg() != 0 {
		return errors.New("balance requires --manifest PATH, --owner-id OWNER_ID and a positive --height with a signed successor")
	}
	owner, err := parseHash(*ownerID, "owner ID")
	if err != nil {
		return err
	}
	manifest, client, err := verificationSource(*path, *endpoint)
	if err != nil {
		return err
	}
	report, err := replayHistory(ctx, client, manifest, *height)
	if err != nil {
		return err
	}
	return writeBalance(stdout, manifest.ChainID(), report.State, owner)
}

func writeBalance(stdout io.Writer, chainID string, state utxo.Snapshot, owner utxo.Hash) error {
	var total utxo.Amount
	for _, output := range state.UTXOs {
		if output.OwnerID != owner {
			continue
		}
		var err error
		total, err = total.Add(output.Amount)
		if err != nil {
			return err
		}
	}
	outputs := ownerOutputs(state, owner)
	return json.NewEncoder(stdout).Encode(struct {
		ChainID string                 `json:"chain_id"`
		Height  uint64                 `json:"execution_height"`
		AppHash string                 `json:"app_hash"`
		OwnerID string                 `json:"owner_id"`
		Atomic  string                 `json:"balance_atomic"`
		QBTC    string                 `json:"balance_qbtc"`
		Count   int                    `json:"unspent_count"`
		Outputs []abciapp.OutputRecord `json:"unspent_outputs"`
	}{
		ChainID: chainID, Height: state.Height, AppHash: hex.EncodeToString(state.AppHash[:]),
		OwnerID: hex.EncodeToString(owner[:]), Atomic: total.String(), QBTC: total.QBTCString(),
		Count: len(outputs), Outputs: outputs,
	})
}
