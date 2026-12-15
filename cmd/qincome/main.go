// Command qincome prints reproducible daily sensitivity cases for QNR2.
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qincome"
)

const (
	day = 86400
	fee = 1_000_000_000_000
)

// subsidy samples one eligible slot. Its payment is independent of whether
// the fourth vote is present. Exclude any subsidy from jumping to the sample.
func subsidy(genesis, start time.Time) (utxo.Amount, error) {
	var validators [4]issuance.Validator
	var votes [4]issuance.Vote
	for i := range validators {
		addr := [20]byte{byte(i + 1)}
		validators[i] = issuance.Validator{Address: addr, Power: 1, Owner: utxo.Hash{byte(i + 1)}}
		votes[i] = issuance.Vote{Address: addr, Power: 1, Flag: types.BlockIDFlagCommit}
	}
	s, err := issuance.New(genesis, validators, nil)
	if err != nil {
		return utxo.Amount{}, err
	}
	height := int64(1)
	s, err = s.Advance(height, genesis, nil, utxo.Amount{})
	if err != nil {
		return utxo.Amount{}, err
	}
	if prev := start.Add(-time.Second); prev.After(genesis) {
		height++
		s, err = s.Advance(height, prev, votes[:], utxo.Amount{})
		if err != nil {
			return utxo.Amount{}, err
		}
	}
	before := s.Totals().Rewards[0]
	for second := range day {
		height++
		s, err = s.Advance(height, start.Add(time.Duration(second)*time.Second), votes[:], utxo.Amount{})
		if err != nil {
			return utxo.Amount{}, err
		}
	}
	return s.Totals().Rewards[0].Sub(before)
}

// Small fixed scenarios bound daily fees by 100 * 10^12 * 86400 < 2^64.
// Split is still performed before scaling to preserve per-block rounding.
func daily(transfers, signers int) (uint64, uint64, error) {
	var mask [4]bool
	for i := range mask {
		mask[i] = i < signers
	}
	credits, burn, err := qincome.Split(utxo.AmountFromUint64(uint64(transfers)*fee), mask)
	if err != nil {
		return 0, 0, err
	}
	perSlot, err := strconv.ParseUint(credits[0].String(), 10, 64)
	if err != nil {
		return 0, 0, err
	}
	destroyed, err := strconv.ParseUint(burn.String(), 10, 64)
	return perSlot * day, destroyed * day, err
}

func run(w io.Writer) error {
	genesis := time.Date(2000, 2, 29, 0, 0, 0, 0, time.UTC)
	expiry := time.Date(2100, 2, 28, 0, 0, 0, 0, time.UTC)
	if _, err := fmt.Fprintln(w, "start_utc,transfers_per_second,signers,slot_subsidy,slot_fee_credit,network_transfer_burn,slot_claim_fee,slot_proceeds,slot_cost,covers_cost"); err != nil {
		return err
	}
	for _, start := range []time.Time{genesis.Add(time.Second), expiry.Add(-24 * time.Hour), expiry, expiry.AddDate(0, 0, 365)} {
		reward, err := subsidy(genesis, start)
		if err != nil {
			return err
		}
		for _, transactions := range []int{0, 1, 10, 100} {
			for _, signers := range []int{3, 4} {
				credit, burn, err := daily(transactions, signers)
				if err != nil {
					return err
				}
				proceeds, err := reward.Add(utxo.AmountFromUint64(credit))
				if err != nil {
					return err
				}
				var claim utxo.Amount
				if proceeds.Cmp(utxo.AmountFromUint64(1)) > 0 {
					claim = utxo.AmountFromUint64(1)
					proceeds, err = proceeds.Sub(claim)
					if err != nil {
						return err
					}
				} else {
					proceeds = utxo.Amount{}
				}
				for _, cost := range []uint64{utxo.AtomicUnitsPerQBTC / 100, utxo.AtomicUnitsPerQBTC / 10} {
					if _, err := fmt.Fprintf(w, "%s,%d,%d,%s,%d,%d,%s,%s,%d,%t\n", start.Format(time.RFC3339), transactions, signers, reward, credit, burn, claim, proceeds, cost, proceeds.Cmp(utxo.AmountFromUint64(cost)) >= 0); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
