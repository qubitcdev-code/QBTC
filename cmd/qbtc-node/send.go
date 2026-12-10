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
	input := flags.String("input", "", "input outpoint as TXID:INDEX")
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
	txID, index, _ := strings.Cut(*input, ":")
	fundingID, err := parseHash(txID, "input transaction ID")
	if err != nil {
		return err
	}
	fundingIndex, err := strconv.ParseUint(index, 10, 32)
	if err != nil {
		return errors.New("--input must have format TXID:INDEX with a zero-based output index")
	}
	outpoint := utxo.Outpoint{TxID: fundingID, Index: uint32(fundingIndex)}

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
	previous, exists := state.UTXOs[outpoint]
	if !exists {
		return fmt.Errorf("input is unknown or already spent at verified height %d", state.Height)
	}
	raw, err := signTransfer(state.NetworkID, public, private, outpoint, previous, recipient, amountUnits, feeUnits)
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

func signTransfer(network utxo.Hash, public *mldsa65.PublicKey, private *mldsa65.PrivateKey, input utxo.Outpoint,
	previous utxo.Output, recipient utxo.Hash, amount, fee utxo.Amount,
) ([]byte, error) {
	var witness utxo.Witness
	public.Pack(&witness.PublicKey)
	owner := utxo.OwnerID(witness.PublicKey)
	if previous.ConditionType != utxo.ConditionMLDSA65 || previous.OwnerID != owner {
		return nil, errors.New("input is not controlled by this wallet")
	}
	cost, err := amount.Add(fee)
	if err != nil || amount.IsZero() {
		return nil, errors.New("input cannot fund the requested amount and fee")
	}
	change, err := previous.Amount.Sub(cost)
	if err != nil {
		return nil, errors.New("input cannot fund the requested amount and fee")
	}
	body := utxo.Body{
		NetworkID: network,
		Inputs:    []utxo.Outpoint{input},
		Outputs:   []utxo.Output{{Amount: amount, ConditionType: utxo.ConditionMLDSA65, OwnerID: recipient}},
	}
	if !change.IsZero() {
		body.Outputs = append(body.Outputs, utxo.Output{Amount: change, ConditionType: utxo.ConditionMLDSA65, OwnerID: owner})
	}
	message, err := utxo.SpendMessage(body, 0, previous)
	if err != nil {
		return nil, err
	}
	// Identical inputs and parameters reproduce the same broadcast hash on retry.
	if err := mldsa65.SignTo(private, message, []byte(utxo.SpendContext), false, witness.Signature[:]); err != nil {
		return nil, fmt.Errorf("sign transfer: %w", err)
	}
	return utxo.EncodeTransaction(utxo.Transaction{Body: body, Witnesses: []utxo.Witness{witness}})
}
