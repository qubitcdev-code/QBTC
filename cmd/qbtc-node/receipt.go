package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/devnet"
)

type receiptOutput struct {
	TxID   string `json:"tx_id"`
	Index  uint32 `json:"index"`
	Owner  string `json:"owner_id"`
	Atomic string `json:"amount_atomic"`
	QBTC   string `json:"amount_qbtc"`
}

func receiptEntry(p utxo.Outpoint, value utxo.Output) receiptOutput {
	return receiptOutput{TxID: hex.EncodeToString(p.TxID[:]), Index: p.Index,
		Owner: hex.EncodeToString(value.OwnerID[:]), Atomic: value.Amount.String(), QBTC: value.Amount.QBTCString()}
}

// Replay has validated the entire block. Resolve inputs against the pre-block
// state and any earlier transactions, even if later spends removed the outputs.
func writeReceipt(stdout io.Writer, chainID string, report devnet.ReplayReport, wanted utxo.Hash) error {
	created := make(map[utxo.Outpoint]utxo.Output)
	for _, raw := range report.Transactions {
		id, _, err := utxo.TransactionIDs(raw)
		if err != nil {
			return err
		}
		tx, err := utxo.DecodeTransaction(raw)
		if err != nil {
			return err
		}
		if !bytes.Equal(raw.Hash(), wanted[:]) {
			for i, out := range tx.Outputs {
				created[utxo.Outpoint{TxID: id, Index: uint32(i)}] = out
			}
			continue
		}
		var inputs, outputs []receiptOutput
		var in, out utxo.Amount
		for _, p := range tx.Inputs {
			value, ok := created[p]
			if !ok {
				value, ok = report.PreviousOutputs[p]
			}
			if !ok {
				return fmt.Errorf("cannot resolve verified input %x:%d", p.TxID, p.Index)
			}
			in, err = in.Add(value.Amount)
			if err != nil {
				return err
			}
			inputs = append(inputs, receiptEntry(p, value))
		}
		for i, value := range tx.Outputs {
			out, err = out.Add(value.Amount)
			if err != nil {
				return err
			}
			outputs = append(outputs, receiptEntry(utxo.Outpoint{TxID: id, Index: uint32(i)}, value))
		}
		fee, err := in.Sub(out)
		if err != nil {
			return err
		}
		state := report.State
		return json.NewEncoder(stdout).Encode(map[string]any{
			"chain_id": chainID, "execution_height": state.Height,
			"block_hash": hex.EncodeToString(state.LastBlockHash[:]), "app_hash": hex.EncodeToString(state.AppHash[:]),
			"results_hash": hex.EncodeToString(report.ResultsHash), "burned_fees": state.BurnedFees.String(),
			"transaction_id": hex.EncodeToString(id[:]), "transaction_hash": hex.EncodeToString(wanted[:]),
			"inputs": inputs, "outputs": outputs,
			"input_total_atomic": in.String(), "input_total_qbtc": in.QBTCString(),
			"output_total_atomic": out.String(), "output_total_qbtc": out.QBTCString(),
			"fee_atomic": fee.String(), "fee_qbtc": fee.QBTCString(),
		})
	}
	return fmt.Errorf("transaction %x was not committed at height %d", wanted, report.State.Height)
}
