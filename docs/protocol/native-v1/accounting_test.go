package main

import (
	"slices"
	"testing"
	"time"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
)

func TestAccounting(t *testing.T) {
	f, v := genesis(), example()
	var set [4]issuance.Validator
	for i, val := range f.validators.Validators {
		set[i] = issuance.Validator{Address: [20]byte(val.Address), Owner: utxo.Hash(f.owners[i].owner), Power: val.VotingPower}
	}
	n := v.Network
	grants := []issuance.Grant{
		{ID: utxo.Hash(hash("grant", n[:], u32(0))), Pool: issuance.Mining, Value: utxo.AmountFromUint64(100)},
		{ID: utxo.Hash(hash("grant", n[:], u32(1))), Pool: issuance.Security, Value: utxo.AmountFromUint64(1)},
	}
	ledger, err := issuance.New(time.Unix(epoch, 0), set, grants)
	if err != nil {
		t.Fatal(err)
	}
	for h, s := range v.States {
		if s.Height != uint64(h) {
			t.Fatal("nonconsecutive snapshot")
		}
		if h > 0 {
			var votes []issuance.Vote
			for _, vote := range f.request(s).DecidedLastCommit.Votes {
				votes = append(votes, issuance.Vote{Address: [20]byte(vote.Validator.Address), Power: vote.Validator.Power, Flag: types.BlockIDFlag(vote.BlockIdFlag)})
			}
			fees := utxo.AmountFromUint64(s.Burned - v.States[h-1].Burned)
			ledger, err = ledger.Advance(int64(h), time.Unix(int64(s.Seconds), int64(s.Nanos)), votes, fees)
			if err != nil {
				t.Fatal(h, err)
			}
			for _, prior := range v.States[h-1].Created {
				if !slices.Contains(s.Created, prior) {
					t.Fatal("lost created ID", h)
				}
			}
		}
		var sum utxo.Amount
		for k, c := range s.Unspent {
			if !slices.Contains(s.Created, k) {
				t.Fatal("unknown ID", h)
			}
			sum, err = sum.Add(utxo.AmountFromUint64(c.Value))
			if err != nil {
				t.Fatal(err)
			}
		}
		totals := ledger.Totals()
		if ledger.Audit(sum) != nil || totals.Burned != utxo.AmountFromUint64(s.Burned) {
			t.Fatal("failed reconciliation", h)
		}
		for i, paid := range totals.Rewards {
			if paid != utxo.AmountFromUint64(s.Paid[i]) {
				t.Fatal("wrong reward", h, i)
			}
			if h == 2 {
				reward := hash("reward", n[:], u64(2), []byte{byte(i)})
				c, ok := s.Unspent[reward]
				if ok != (i < 3) || (ok && (c.First != 3 || c.Owner != f.owners[i].owner || c.Value != s.Paid[i])) {
					t.Fatal("wrong reward output", i)
				}
			}
		}
	}
}
