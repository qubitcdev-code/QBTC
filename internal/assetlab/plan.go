package assetlab

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"slices"

	utxo "github.com/qubitcdev-code/QBTC"
)

// Plan fills the network, inputs and native change from a verified state.
// The caller supplies only the operation, asset, recipient, quantity and fee.
// Planning neither reserves nor consumes any outputs.
func (s *State) Plan(owner utxo.Hash, request Body) (Body, error) {
	if s == nil {
		return Body{}, errors.New("missing asset state")
	}
	if request.Network != (utxo.Hash{}) {
		if request.Network != s.Network {
			return Body{}, utxo.ErrNetwork
		}
		return Body{}, errors.New("network must be derived from state")
	}
	if request.Native != (utxo.Outpoint{}) || request.Tokens != nil || !request.Change.IsZero() {
		return Body{}, errors.New("inputs and native change must be derived from state")
	}
	if owner == (utxo.Hash{}) || request.Recipient == (utxo.Hash{}) {
		return Body{}, errors.New("sender and recipient owner IDs are required")
	}
	if request.Quantity.IsZero() || request.Fee.IsZero() {
		return Body{}, utxo.ErrAmount
	}
	if request.Op == Transfer {
		if _, exists := s.Assets[request.Asset]; !exists || request.Asset == (utxo.Hash{}) {
			return Body{}, errors.New("unknown asset")
		}
	} else if err := request.validate(owner); err != nil {
		return Body{}, err
	}
	if err := s.Validate(); err != nil {
		return Body{}, err
	}

	var native utxo.Outpoint
	var nativeAmount utxo.Amount
	var tokens []utxo.Outpoint
	for p, out := range s.Outputs {
		if out.Owner != owner {
			continue
		}
		if out.Asset == (utxo.Hash{}) {
			if out.Amount.Cmp(request.Fee) < 0 {
				continue
			}
			if nativeAmount.IsZero() || out.Amount.Cmp(nativeAmount) < 0 ||
				(out.Amount == nativeAmount && comparePoints(p, native) < 0) {
				native, nativeAmount = p, out.Amount
			}
		} else if request.Op == Transfer && out.Asset == request.Asset {
			tokens = append(tokens, p)
		}
	}
	if nativeAmount.IsZero() {
		return Body{}, errors.New("no single native output covers the fee")
	}
	change, err := nativeAmount.Sub(request.Fee)
	if err != nil {
		return Body{}, err
	}
	request.Network, request.Native, request.Change = s.Network, native, change
	if request.Op == Transfer {
		request.Tokens, err = s.planTokens(tokens, request.Quantity)
		if err != nil {
			return Body{}, err
		}
	}
	return request, nil
}

func comparePoints(a, b utxo.Outpoint) int {
	if order := bytes.Compare(a.TxID[:], b.TxID[:]); order != 0 {
		return order
	}
	return cmp.Compare(a.Index, b.Index)
}

func (s *State) planTokens(points []utxo.Outpoint, quantity utxo.Amount) ([]utxo.Outpoint, error) {
	// Sufficient single outputs sort first, smallest to largest. Otherwise
	// take the largest remaining outputs to minimize the number of inputs.
	slices.SortFunc(points, func(a, b utxo.Outpoint) int {
		x, y := s.Outputs[a].Amount, s.Outputs[b].Amount
		if order := x.Cmp(y); order != 0 {
			if x.Cmp(quantity) >= 0 && y.Cmp(quantity) >= 0 {
				return order
			}
			return -order
		}
		return comparePoints(a, b)
	})
	var total utxo.Amount
	for i, p := range points {
		var err error
		total, err = total.Add(s.Outputs[p].Amount)
		if err != nil {
			return nil, err
		}
		if total.Cmp(quantity) >= 0 {
			if i >= maxTokens {
				return nil, fmt.Errorf("transfer requires more than %d token inputs", maxTokens)
			}
			return slices.Clone(points[:i+1]), nil
		}
	}
	return nil, errors.New("insufficient token balance")
}
