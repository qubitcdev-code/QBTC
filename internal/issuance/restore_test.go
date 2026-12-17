package issuance

import (
	"testing"
	"time"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestRestoreIssuance(t *testing.T) {
	set, votes := fixture(equal)
	genesis, err := New(start, set, []Grant{{utxo.Hash{1}, Security, atom(11)}, {utxo.Hash{2}, Mining, atom(9)}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := genesis.Advance(1, start, nil, atom(2))
	if err != nil {
		t.Fatal(err)
	}
	if one, err := genesis.Restore(1, start, nil, s.Totals(), atom(18)); err != nil || one != s {
		t.Fatal("height one", err)
	}
	votes[3].Flag = types.BlockIDFlagNil
	at := start.Add(73*time.Second + 7*time.Nanosecond)
	s, err = s.Advance(2, at, votes, atom(1))
	if err != nil {
		t.Fatal(err)
	}
	outstanding, err := s.totals.Gross.Sub(s.totals.Burned)
	if err != nil {
		t.Fatal(err)
	}
	got, err := genesis.Restore(2, at, votes, s.Totals(), outstanding)
	if err != nil || got != s {
		t.Fatal("lost deadline, initial allocation or last timestamp", err)
	}
	for _, next := range []time.Time{at.Add(time.Second), s.deadline.Add(-time.Nanosecond), s.deadline} {
		want, err := s.Advance(3, next, votes, atom(1))
		if err != nil {
			t.Fatal(err)
		}
		if after, err := got.Advance(3, next, votes, atom(1)); err != nil || after != want {
			t.Fatal("restored issuance diverged", next, err)
		}
	}
	other := s.Totals()
	other.Issued[Mining], other.Issued[Quiz] = atom(8), atom(1)
	for _, test := range []struct {
		base   State
		height int64
		time   time.Time
		votes  []Vote
		totals Totals
		left   utxo.Amount
	}{
		{s, 2, at, votes, s.Totals(), outstanding},
		{genesis, 0, at, votes, s.Totals(), outstanding},
		{genesis, 1, start, votes, genesis.Totals(), atom(20)},
		{genesis, 2, start, votes, s.Totals(), outstanding},
		{genesis, 2, at, votes[:3], s.Totals(), outstanding},
		{genesis, 2, at, votes, other, outstanding},
		{genesis, 2, at, votes, s.Totals(), atom(0)},
		{genesis, 2, start.Add(time.Second), votes, s.Totals(), outstanding},
	} {
		if _, err := test.base.Restore(test.height, test.time, test.votes, test.totals, test.left); err == nil {
			t.Fatal("accepted inconsistent issuance", test)
		}
	}
}
