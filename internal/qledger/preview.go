package qledger

import (
	"bytes"

	utxo "github.com/qubitcdev-code/QBTC"
)

// TransferInputs returns the ordered proof request for a signed QNR2
// transfer. Authorization requires the authenticated coins and PreviewTransfer.
func TransferInputs(network utxo.Hash, raw []byte) ([]utxo.Outpoint, error) {
	if len(raw) > utxo.MaxTransactionBytes || !bytes.HasPrefix(raw, []byte(magic)) {
		return nil, utxo.ErrEncoding
	}
	tx, err := utxo.DecodeTransaction(raw[len(magic):])
	if err != nil {
		return nil, err
	}
	if tx.NetworkID != network {
		return nil, utxo.ErrNetwork
	}
	if _, err := EncodePoints(tx.Inputs); err != nil {
		return nil, utxo.ErrInput
	}
	var total utxo.Amount
	for _, output := range tx.Outputs {
		total, err = total.Add(output.Amount)
		if output.Amount.IsZero() || err != nil {
			return nil, utxo.ErrAmount
		}
	}
	return tx.Inputs, nil
}

// PreviewTransfer runs the normal spend checks at candidate height H+1.
// Supply the verified coins at H in TransferInputs order. This reads no
// private material and cannot reserve inputs or check historical IDs.
func PreviewTransfer(network utxo.Hash, height int64, raw []byte, coins []*Coin) (id utxo.Hash, fee utxo.Amount, err error) {
	if height < 1 {
		return id, fee, utxo.ErrHeight
	}
	if len(coins) == 0 || len(coins) > utxo.MaxInputs {
		return id, fee, utxo.ErrInput
	}
	next := 0
	lookup := func(utxo.Outpoint) (Coin, error) {
		if next >= len(coins) || coins[next] == nil {
			return Coin{}, utxo.ErrInput
		}
		coin := *coins[next]
		next++
		return coin, nil
	}
	create := func(txID utxo.Hash, _ []Coin) error {
		if next != len(coins) {
			return utxo.ErrInput
		}
		id = txID
		return nil
	}
	remaining := utxo.MaxInputs
	fee, err = transfer(raw, network, height, &remaining, lookup, func(utxo.Outpoint) {}, create)
	return id, fee, err
}
