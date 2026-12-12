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
	"slices"
	"strings"
	"time"

	rpc "github.com/cometbft/cometbft/rpc/client/http"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/abciapp"
	"github.com/qubitcdev-code/QBTC/devnet"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const (
	defaultRPC       = "http://127.0.0.1:26657"
	rpcResponseLimit = 8 * 1024 * 1024
)

type boundedRPCTransport struct{}

func (boundedRPCTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	response.Body = http.MaxBytesReader(nil, response.Body, rpcResponseLimit)
	return response, nil
}

type verifiedInput struct {
	TxID  string `json:"tx_id"`
	Index uint32 `json:"index"`
}

func verifyHistory(ctx context.Context, command string, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("manifest", "", "trusted QBTC genesis manifest")
	endpoint := flags.String("rpc", defaultRPC, "CometBFT RPC endpoint")
	height := flags.Int64("height", 0, "application execution height")
	txHash := flags.String("tx-hash", "", "optional CometBFT transaction hash")
	var ownerID string
	if command == "verify" {
		flags.StringVar(&ownerID, "owner-id", "", "optional filter for verified unspent outputs")
	}
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if command == "receipt" && (*txHash == "" || *path == "" || *height < 0 || *height == math.MaxInt64 || flags.NArg() != 0) {
		return errors.New("receipt requires --manifest PATH and --tx-hash HASH with an optional inclusion height")
	}
	if *path == "" || *height < 0 || *height == math.MaxInt64 || (*height == 0 && *txHash == "") || flags.NArg() != 0 {
		return errors.New("verify requires --manifest PATH and either a positive --height with a signed successor or --tx-hash HASH")
	}

	var wanted, owner utxo.Hash
	if *txHash != "" {
		parsed, err := parseHash(*txHash, "transaction hash")
		if err != nil {
			return err
		}
		wanted = parsed
	}
	if ownerID != "" {
		parsed, err := parseHash(ownerID, "owner ID")
		if err != nil {
			return err
		}
		owner = parsed
	}
	manifest, client, err := verificationSource(*path, *endpoint)
	if err != nil {
		return err
	}
	if *height == 0 {
		result, err := client.Tx(ctx, wanted[:], false)
		if err != nil {
			return fmt.Errorf("look up inclusion height for %x. Retry after inclusion or supply --height: %w", wanted, err)
		}
		if result.Height < 1 || result.Height == math.MaxInt64 || !bytes.Equal(result.Hash, wanted[:]) {
			return errors.New("RPC returned an invalid transaction index entry")
		}
		// The index supplies a height hint. Replay below authenticates the block and transaction.
		*height = result.Height
	}
	report, err := replayForCommand(ctx, client, manifest, *height, command == "receipt")
	if err != nil {
		return err
	}

	if command == "receipt" {
		return writeReceipt(stdout, manifest.ChainID(), report, wanted)
	}
	output := struct {
		ChainID           string                  `json:"chain_id"`
		Height            uint64                  `json:"execution_height"`
		BlockHash         string                  `json:"block_hash"`
		AppHash           string                  `json:"app_hash"`
		ResultsHash       string                  `json:"results_hash"`
		BurnedFees        string                  `json:"burned_fees"`
		TransactionHash   string                  `json:"transaction_hash,omitempty"`
		TransactionID     string                  `json:"transaction_id,omitempty"`
		TransactionInputs []verifiedInput         `json:"transaction_inputs,omitempty"`
		TransactionCount  uint32                  `json:"transaction_count"`
		UnspentOutputs    *[]abciapp.OutputRecord `json:"unspent_outputs,omitempty"`
	}{
		ChainID: manifest.ChainID(), Height: report.State.Height,
		BlockHash: hex.EncodeToString(report.State.LastBlockHash[:]),
		AppHash:   hex.EncodeToString(report.State.AppHash[:]), ResultsHash: hex.EncodeToString(report.ResultsHash),
		BurnedFees: report.State.BurnedFees.String(), TransactionCount: report.State.TransactionCount,
	}
	if *txHash != "" {
		for _, tx := range report.Transactions {
			if bytes.Equal(tx.Hash(), wanted[:]) {
				bodyID, _, err := utxo.TransactionIDs(tx)
				if err != nil {
					return err
				}
				output.TransactionID = hex.EncodeToString(bodyID[:])
				output.TransactionHash = hex.EncodeToString(wanted[:])
				decoded, err := utxo.DecodeTransaction(tx)
				if err != nil {
					return err
				}
				for _, input := range decoded.Inputs {
					output.TransactionInputs = append(output.TransactionInputs,
						verifiedInput{TxID: hex.EncodeToString(input.TxID[:]), Index: input.Index})
				}
				break
			}
		}
		if output.TransactionHash == "" {
			return fmt.Errorf("transaction %x was not committed at height %d", wanted, *height)
		}
	}
	if ownerID != "" {
		outputs := ownerOutputs(report.State, owner)
		output.UnspentOutputs = &outputs
	}
	return json.NewEncoder(stdout).Encode(output)
}

func ownerOutputs(state utxo.Snapshot, owner utxo.Hash) []abciapp.OutputRecord {
	ownerID := hex.EncodeToString(owner[:])
	outputs := make([]abciapp.OutputRecord, 0)
	for outpoint, output := range state.UTXOs {
		if output.OwnerID == owner {
			outputs = append(outputs, abciapp.OutputRecord{
				TxID: hex.EncodeToString(outpoint.TxID[:]), Index: outpoint.Index,
				Amount: output.Amount.String(), OwnerID: ownerID, ConditionType: output.ConditionType,
			})
		}
	}
	slices.SortFunc(outputs, func(a, b abciapp.OutputRecord) int {
		if a.TxID != b.TxID {
			return strings.Compare(a.TxID, b.TxID)
		}
		switch {
		case a.Index < b.Index:
			return -1
		case a.Index > b.Index:
			return 1
		default:
			return 0
		}
	})
	return outputs
}

func parseHash(value, name string) (utxo.Hash, error) {
	raw, err := hex.DecodeString(value)
	if err != nil || len(raw) != len(utxo.Hash{}) {
		return utxo.Hash{}, fmt.Errorf("%s must contain 64 hexadecimal digits", name)
	}
	return utxo.Hash(raw), nil
}

func verificationSource(path, endpoint string) (*genesis.Manifest, *rpc.HTTP, error) {
	remote, err := url.Parse(endpoint)
	if err != nil || (remote.Scheme != "http" && remote.Scheme != "https") || remote.Hostname() == "" ||
		remote.User != nil || remote.RawQuery != "" || remote.Fragment != "" {
		return nil, nil, errors.New("RPC endpoint must be an HTTP or HTTPS URL without credentials, a query, or a fragment")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read trusted manifest: %w", err)
	}
	manifest, err := genesis.Parse(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("validate trusted manifest: %w", err)
	}
	client, err := rpc.NewWithClient(remote.String(), "/websocket", &http.Client{
		Timeout: 15 * time.Second, Transport: boundedRPCTransport{},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("configure RPC client: %w", err)
	}
	return manifest, client, nil
}

func replayHistory(ctx context.Context, client *rpc.HTTP, manifest *genesis.Manifest, height int64) (devnet.ReplayReport, error) {
	return replayForCommand(ctx, client, manifest, height, false)
}

func replayForCommand(ctx context.Context, client *rpc.HTTP, manifest *genesis.Manifest, height int64, withInputs bool) (devnet.ReplayReport, error) {
	dir, err := os.MkdirTemp("", "qbtc-replay-")
	if err != nil {
		return devnet.ReplayReport{}, fmt.Errorf("create verification database directory: %w", err)
	}
	defer os.RemoveAll(dir)
	if withInputs {
		return devnet.ReplayWithInputs(ctx, client, manifest, filepath.Join(dir, "ledger.db"), height)
	}
	return devnet.Replay(ctx, client, manifest, filepath.Join(dir, "ledger.db"), height)
}
