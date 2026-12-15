// Package qincome implements the experimental four-slot QNR2 fee split.
package qincome

import (
	"math/big"

	utxo "github.com/qubitcdev-code/QBTC"
)

// Split allocates a block's total successful transfer fees. The caller verifies
// equal powers and quorum and supplies an empty mask for height one.
func Split(fees utxo.Amount, eligible [4]bool) (credits [4]utxo.Amount, burn utxo.Amount, err error) {
	if fees.IsZero() {
		return credits, fees, nil
	}
	atoms, ok := new(big.Int).SetString(fees.String(), 10)
	if !ok {
		return credits, burn, utxo.ErrAmount
	}
	share, err := utxo.ParseAmount(atoms.Quo(atoms, big.NewInt(8)).String())
	if err != nil {
		return credits, burn, err
	}
	burn = fees
	for i, signed := range eligible {
		if signed {
			credits[i] = share
			burn, err = burn.Sub(share)
			if err != nil {
				return [4]utxo.Amount{}, utxo.Amount{}, err
			}
		}
	}
	return credits, burn, nil
}
