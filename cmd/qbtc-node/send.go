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
	"slices"
	"strconv"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

func sendTransfer(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("send", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("manifest", "", "trusted QBTC genesis manifest")
	endpoint := flags.String("rpc", defaultRPC, "CometBFT RPC endpoint")
	snapshotPath := flags.String("snapshot", "", "complete UTXO snapshot with a signed successor")
	wallet := flags.String("wallet", "", "private test wallet path")
	var inputs []utxo.Outpoint
	flags.Func("input", "input outpoint as TXID:INDEX, repeat in spending order", func(value string) error {
		if len(inputs) == utxo.MaxInputs {
			return fmt.Errorf("at most %d inputs are supported", utxo.MaxInputs)
		}
		outpoint, err := parseInputOutpoint(value)
		if err != nil {
			return err
		}
		if slices.Contains(inputs, outpoint) {
			return errors.New("duplicate input outpoint")
		}
		inputs = append(inputs, outpoint)
		return nil
	})
	to := flags.String("to", "", "recipient owner ID")
	amount := flags.String("amount", "", "recipient amount in atomic units")
	fee := flags.String("fee", "", "explicit fee in atomic units")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *path == "" || *wallet == "" || flags.NArg() != 0 {
		return errors.New("send requires --manifest PATH and --wallet PATH")
	}
	if len(inputs) == 0 {
		return errors.New("send requires at least one --input TXID:INDEX")
	}
	amountUnits, err := utxo.ParseAmount(*amount)
	if err != nil || amountUnits.IsZero() {
		return errors.New("--amount must be positive and within the monetary bound")
	}
	feeUnits, err := utxo.ParseAmount(*fee)
	if err != nil {
		return errors.New("--fee requires a nonnegative atomic-unit amount within the monetary bound")
	}
	recipient, err := parseHash(*to, "recipient owner ID")
	if err != nil {
		return err
	}
	public, private, err := loadWallet(*wallet)
	if err != nil {
		return err
	}
	manifest, client, err := verificationSource(*path, *endpoint)
	if err != nil {
		return err
	}
	status, err := client.Status(ctx)
	if err != nil {
		return fmt.Errorf("read RPC status: %w", err)
	}
	if status.NodeInfo.Network != manifest.ChainID() {
		return errors.New("RPC chain does not match the trusted manifest")
	}
	if status.SyncInfo.CatchingUp || status.SyncInfo.LatestBlockHeight < 2 {
		return errors.New("wait for a synced RPC endpoint with a signed successor")
	}
	var state utxo.Snapshot
	if *snapshotPath == "" {
		report, err := replayHistory(ctx, client, manifest, status.SyncInfo.LatestBlockHeight-1)
		if err != nil {
			return err
		}
		state = report.State
	} else {
		report, err := authenticateSnapshot(ctx, client, manifest, *snapshotPath)
		if err != nil {
			return err
		}
		state = report.State
	}
	raw, err := signTransfer(state, public, private, inputs, recipient, amountUnits, feeUnits)
	if err != nil {
		return err
	}
	bodyID, transportID, err := utxo.TransactionIDs(raw)
	if err != nil {
		return err
	}

	admission, err := client.BroadcastTxSync(ctx, raw)
	if err != nil {
		return fmt.Errorf("broadcast outcome is unknown for hash %x. Check inclusion before retrying: %w", transportID, err)
	}
	if !bytes.Equal(admission.Hash, transportID[:]) {
		return fmt.Errorf("RPC returned a different transport hash. Check inclusion for %x before retrying", transportID)
	}
	if admission.Code != 0 {
		return fmt.Errorf("RPC rejected transaction %x with CheckTx code %d: %q", transportID, admission.Code, admission.Log)
	}
	return json.NewEncoder(stdout).Encode(struct {
		TransactionID   string `json:"transaction_id"`
		TransactionHash string `json:"transaction_hash"`
		InputHeight     uint64 `json:"verified_input_height"`
	}{
		TransactionID: hex.EncodeToString(bodyID[:]), TransactionHash: hex.EncodeToString(transportID[:]),
		InputHeight: state.Height,
	})
}

func parseInputOutpoint(value string) (utxo.Outpoint, error) {
	txID, index, _ := strings.Cut(value, ":")
	fundingID, err := parseHash(txID, "input transaction ID")
	if err != nil {
		return utxo.Outpoint{}, err
	}
	fundingIndex, err := strconv.ParseUint(index, 10, 32)
	if err != nil {
		return utxo.Outpoint{}, errors.New("--input must have format TXID:INDEX with a zero-based output index")
	}
	return utxo.Outpoint{TxID: fundingID, Index: uint32(fundingIndex)}, nil
}

func signTransfer(state utxo.Snapshot, public *mldsa65.PublicKey, private *mldsa65.PrivateKey, inputs []utxo.Outpoint,
	recipient utxo.Hash, amount, fee utxo.Amount,
) ([]byte, error) {
	var packed [mldsa65.PublicKeySize]byte
	public.Pack(&packed)
	owner := utxo.OwnerID(packed)

	cost, err := amount.Add(fee)
	if err != nil || amount.IsZero() {
		return nil, errors.New("invalid combined amount and fee")
	}
	var total utxo.Amount
	for i, input := range inputs {
		previous, exists := state.UTXOs[input]
		if !exists {
			return nil, fmt.Errorf("input is unknown or already spent at verified height %d (input %d)", state.Height, i+1)
		}
		if previous.ConditionType != utxo.ConditionMLDSA65 || previous.OwnerID != owner {
			return nil, fmt.Errorf("input %d is not controlled by this wallet", i+1)
		}
		total, err = total.Add(previous.Amount)
		if err != nil {
			return nil, fmt.Errorf("input total exceeds the monetary bound: %w", err)
		}
	}
	change, err := total.Sub(cost)
	if err != nil {
		return nil, errors.New("inputs cannot fund the requested amount and fee")
	}
	body := utxo.Body{
		NetworkID: state.NetworkID,
		Inputs:    inputs,
		Outputs:   []utxo.Output{{Amount: amount, ConditionType: utxo.ConditionMLDSA65, OwnerID: recipient}},
	}
	if !change.IsZero() {
		body.Outputs = append(body.Outputs, utxo.Output{Amount: change, ConditionType: utxo.ConditionMLDSA65, OwnerID: owner})
	}
	witnesses := make([]utxo.Witness, len(inputs))
	for i, input := range inputs {
		message, err := utxo.SpendMessage(body, uint32(i), state.UTXOs[input])
		if err != nil {
			return nil, err
		}
		witnesses[i].PublicKey = packed
		// The same ordered inputs and parameters reproduce the same broadcast hash.
		if err := mldsa65.SignTo(private, message, []byte(utxo.SpendContext), false, witnesses[i].Signature[:]); err != nil {
			return nil, fmt.Errorf("sign input %d: %w", i+1, err)
		}
	}
	return utxo.EncodeTransaction(utxo.Transaction{Body: body, Witnesses: witnesses})
}
