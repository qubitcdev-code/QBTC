package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"slices"

	utxo "github.com/qubitcdev-code/QBTC"
)

func walletPreview(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("preview", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("manifest", "", "trusted QBTC genesis manifest")
	endpoint := flags.String("rpc", defaultRPC, "CometBFT RPC endpoint")
	height := flags.Int64("height", 0, "application execution height")
	id := flags.String("owner-id", "", "public owner ID")
	to := flags.String("to", "", "recipient owner ID")
	units := flags.String("amount", "", "recipient amount in atomic units")
	feeUnits := flags.String("fee", "", "explicit fee in atomic units")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *path == "" || *height < 1 || *height == math.MaxInt64 || flags.NArg() != 0 {
		return errors.New("preview requires --manifest PATH and a positive --height with a signed successor")
	}
	owner, err := parseHash(*id, "owner ID")
	if err != nil {
		return err
	}
	recipient, err := parseHash(*to, "recipient owner ID")
	if err != nil {
		return err
	}
	amount, err := utxo.ParseAmount(*units)
	if err != nil || amount.IsZero() {
		return errors.New("--amount must be positive and within the monetary bound")
	}
	fee, err := utxo.ParseAmount(*feeUnits)
	if err != nil {
		return errors.New("--fee requires a nonnegative atomic-unit amount within the monetary bound")
	}
	cost, err := amount.Add(fee)
	if err != nil {
		return errors.New("invalid combined amount and fee")
	}
	manifest, client, err := verificationSource(*path, *endpoint)
	if err != nil {
		return err
	}
	report, err := replayHistory(ctx, client, manifest, *height)
	if err != nil {
		return err
	}
	state := report.State
	inputs, total, err := selectInputs(state, owner, cost)
	if err != nil {
		return err
	}
	change, err := total.Sub(cost)
	if err != nil {
		return err
	}
	points := make([]string, len(inputs))
	for i, p := range inputs {
		points[i] = fmt.Sprintf("%x:%d", p.TxID, p.Index)
	}
	result := map[string]any{
		"chain_id": manifest.ChainID(), "execution_height": state.Height, "app_hash": hex.EncodeToString(state.AppHash[:]),
		"owner_id": hex.EncodeToString(owner[:]), "to": hex.EncodeToString(recipient[:]), "inputs": points,
	}
	for name, value := range map[string]utxo.Amount{"amount": amount, "fee": fee, "cost": cost, "input_total": total, "change": change} {
		result[name+"_atomic"] = value.String()
		result[name+"_qbtc"] = value.QBTCString()
	}
	return json.NewEncoder(stdout).Encode(result)
}

func selectInputs(state utxo.Snapshot, owner utxo.Hash, cost utxo.Amount) ([]utxo.Outpoint, utxo.Amount, error) {
	var total utxo.Amount
	if cost.IsZero() {
		return nil, total, errors.New("cost must be positive")
	}
	var points []utxo.Outpoint
	for p, out := range state.UTXOs {
		if out.OwnerID == owner && out.ConditionType == utxo.ConditionMLDSA65 {
			points = append(points, p)
		}
	}
	slices.SortFunc(points, func(a, b utxo.Outpoint) int {
		x, y := state.UTXOs[a].Amount, state.UTXOs[b].Amount
		// Sufficient outputs first in ascending order, then smaller outputs in descending order.
		if c := x.Cmp(y); c != 0 {
			if x.Cmp(cost) >= 0 && y.Cmp(cost) >= 0 {
				return c
			}
			return -c
		}
		if c := bytes.Compare(a.TxID[:], b.TxID[:]); c != 0 {
			return c
		}
		return cmp.Compare(a.Index, b.Index)
	})
	for i, p := range points {
		var err error
		total, err = total.Add(state.UTXOs[p].Amount)
		if err != nil {
			return nil, utxo.Amount{}, err
		}
		if total.Cmp(cost) >= 0 {
			if i >= utxo.MaxInputs {
				return nil, utxo.Amount{}, fmt.Errorf("transfer requires more than %d inputs", utxo.MaxInputs)
			}
			return points[:i+1], total, nil
		}
	}
	return nil, utxo.Amount{}, errors.New("insufficient funds for amount and fee")
}
