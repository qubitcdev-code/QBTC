// Package issuance implements the isolated reward experiment. Callers must
// authenticate the genesis, block time and embedded commit before use.
package issuance

import (
	"bytes"
	"errors"
	"math/big"
	"time"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

type Pool uint8

const (
	Mining Pool = iota
	Quiz
	Security
	Treasury
	Contributors
	Reserve
	pools
)

type Grant struct {
	ID    utxo.Hash
	Pool  Pool
	Value utxo.Amount
}

type Validator struct {
	Address [20]byte
	Owner   utxo.Hash
	Power   int64
}

type Vote struct {
	Address [20]byte
	Power   int64
	Flag    types.BlockIDFlag
}

type Totals struct {
	Issued        [pools]utxo.Amount
	Gross, Burned utxo.Amount
	Rewards       [4]utxo.Amount
}

// State is copied on transition. Rewards follow immutable genesis slot order.
type State struct {
	totals                  Totals
	validators              [4]Validator
	power                   int64
	genesis, deadline, last time.Time
	initial                 utxo.Amount
	height                  int64
}

var errInvalid = errors.New("invalid issuance transition")

func whole(s string) utxo.Amount {
	a, err := utxo.ParseQBTC(s)
	if err != nil {
		panic(err)
	}
	return a
}

var limits = [pools]utxo.Amount{whole("9500000"), whole("500000"), whole("6000000"), whole("2000000"), whole("2000000"), whole("1000000")}

func (t *Totals) charge(pool Pool, a utxo.Amount) error {
	if pool >= Reserve || a.IsZero() {
		return errInvalid
	}
	v, err := t.Issued[pool].Add(a)
	if err != nil || v.Cmp(limits[pool]) > 0 {
		return errInvalid
	}
	gross, err := t.Gross.Add(a)
	if err != nil {
		return errInvalid
	}
	t.Issued[pool], t.Gross = v, gross
	return nil
}

func (s State) Totals() Totals { return s.totals }

// Restore resumes a verified snapshot using the original genesis state's
// validator order, powers, time window and initial security allocation.
// The caller authenticates the header and sums outstanding value separately.
func (s State) Restore(height int64, at time.Time, votes []Vote, totals Totals, outstanding utxo.Amount) (State, error) {
	now := at.UTC()
	if s.height != 0 || height < 1 || now.Year() > 9999 || s.power <= 0 {
		return State{}, errInvalid
	}
	if height == 1 {
		if !now.Equal(s.genesis) || len(votes) != 0 {
			return State{}, errInvalid
		}
	} else if !now.After(s.genesis) || !s.quorum(votes) {
		return State{}, errInvalid
	}
	for i, original := range s.totals.Issued {
		if Pool(i) != Security && totals.Issued[i] != original {
			return State{}, errInvalid
		}
	}
	// Missed votes, long gaps and rounding can reduce issuance, never
	// increase it beyond the cumulative schedule at the snapshot time.
	budget, err := limits[Security].Sub(s.initial)
	if err != nil {
		return State{}, err
	}
	duration := s.deadline.Unix() - s.genesis.Unix()
	ceiling, err := scale(budget, min(now.Unix()-s.genesis.Unix(), duration), duration)
	if err != nil {
		return State{}, err
	}
	paid, err := totals.Issued[Security].Sub(s.initial)
	if err != nil || paid.Cmp(ceiling) > 0 {
		return State{}, errInvalid
	}
	s.height, s.last, s.totals = height, now, totals
	if err := s.Audit(outstanding); err != nil {
		return State{}, err
	}
	return s, nil
}

// Audit takes the independently summed outstanding outputs, including locks.
func (s State) Audit(outstanding utxo.Amount) error {
	t := s.totals
	if s.power <= 0 || !t.Issued[Reserve].IsZero() {
		return errInvalid
	}
	var sum utxo.Amount
	for i, a := range t.Issued {
		if a.Cmp(limits[i]) > 0 {
			return errInvalid
		}
		var err error
		sum, err = sum.Add(a)
		if err != nil {
			return errInvalid
		}
	}
	community, err := t.Issued[Mining].Add(t.Issued[Quiz])
	if err != nil || community.Cmp(whole("10000000")) > 0 || sum != t.Gross || sum.Cmp(whole("21000000")) > 0 {
		return errInvalid
	}
	accounted, err := outstanding.Add(t.Burned)
	if err != nil || accounted != sum {
		return errInvalid
	}
	paid := s.initial
	for _, a := range t.Rewards {
		paid, err = paid.Add(a)
		if err != nil {
			return errInvalid
		}
	}
	if paid != t.Issued[Security] {
		return errInvalid
	}
	return nil
}

func New(genesis time.Time, validators [4]Validator, grants []Grant) (State, error) {
	g := genesis.UTC()
	if g.Year() < 1 || g.Year() > 9899 || g.Nanosecond() != 0 {
		return State{}, errInvalid
	}
	end := g.AddDate(100, 0, 0)
	if end.Month() != g.Month() {
		end = end.AddDate(0, 0, -1)
	}
	s := State{genesis: g, last: g, deadline: end, validators: validators}
	for i, v := range validators {
		if v.Power <= 0 || v.Power > types.MaxTotalVotingPower-s.power {
			return State{}, errInvalid
		}
		// Match CometBFT ValidatorsByVotingPower without reordering payout slots.
		if i > 0 {
			prev := validators[i-1]
			if prev.Power < v.Power || (prev.Power == v.Power && bytes.Compare(prev.Address[:], v.Address[:]) >= 0) {
				return State{}, errInvalid
			}
		}
		for _, prev := range validators[:i] {
			if prev.Address == v.Address || prev.Owner == v.Owner {
				return State{}, errInvalid
			}
		}
		s.power += v.Power
	}
	seen := make(map[utxo.Hash]bool)
	for _, g := range grants {
		if seen[g.ID] || s.totals.charge(g.Pool, g.Value) != nil {
			return State{}, errInvalid
		}
		seen[g.ID] = true
	}
	s.initial = s.totals.Issued[Security]
	if err := s.Audit(s.totals.Gross); err != nil {
		return State{}, err
	}
	return s, nil
}

// scale floors once after wide multiplication. Inputs are bounded by the
// window or total power, so the quotient cannot exceed the original amount.
func scale(a utxo.Amount, n, d int64) (utxo.Amount, error) {
	x, ok := new(big.Int).SetString(a.String(), 10)
	if !ok || d <= 0 || n < 0 || n > d {
		return utxo.Amount{}, errInvalid
	}
	x.Mul(x, big.NewInt(n)).Quo(x, big.NewInt(d))
	return utxo.ParseAmount(x.String())
}

func (s State) delta(now time.Time) (utxo.Amount, error) {
	if !now.Before(s.deadline) {
		return utxo.Amount{}, nil
	}
	t := now.Unix() - s.genesis.Unix()
	p := max(s.last.Unix()-s.genesis.Unix(), t-10)
	duration := s.deadline.Unix() - s.genesis.Unix()
	remaining, err := limits[Security].Sub(s.initial)
	if err != nil {
		return utxo.Amount{}, err
	}
	high, err := scale(remaining, t, duration)
	if err != nil {
		return utxo.Amount{}, err
	}
	low, err := scale(remaining, p, duration)
	if err != nil {
		return utxo.Amount{}, err
	}
	return high.Sub(low)
}

func (s State) quorum(votes []Vote) bool {
	if len(votes) != len(s.validators) {
		return false
	}
	var signed int64
	for i, v := range votes {
		validator := s.validators[i]
		if v.Address != validator.Address || v.Power != validator.Power {
			return false
		}
		switch v.Flag {
		case types.BlockIDFlagCommit:
			signed += v.Power
		case types.BlockIDFlagAbsent, types.BlockIDFlagNil:
		default:
			return false
		}
	}
	return signed*3 > s.power*2
}

// Advance returns the original state on failure. The caller applies reward
// differences after transfers and audits real UTXOs before atomic persistence.
func (s State) Advance(height int64, at time.Time, votes []Vote, fees utxo.Amount) (State, error) {
	now := at.UTC()
	if s.power <= 0 || height < 1 || height != s.height+1 || now.Year() > 9999 {
		return s, errInvalid
	}
	if height == 1 {
		if !now.Equal(s.genesis) || len(votes) != 0 {
			return s, errInvalid
		}
	} else if !now.After(s.last) || !s.quorum(votes) {
		return s, errInvalid
	}
	next := s
	burned, err := s.totals.Burned.Add(fees)
	if err != nil || burned.Cmp(s.totals.Gross) > 0 {
		return s, errInvalid
	}
	next.totals.Burned = burned
	delta, err := s.delta(now)
	if err != nil {
		return s, err
	}
	for i, v := range votes {
		if v.Flag != types.BlockIDFlagCommit {
			continue
		}
		a, err := scale(delta, v.Power, s.power)
		if err != nil {
			return s, err
		}
		if a.IsZero() {
			continue
		}
		if err := next.totals.charge(Security, a); err != nil {
			return s, err
		}
		next.totals.Rewards[i], err = s.totals.Rewards[i].Add(a)
		if err != nil {
			return s, err
		}
	}
	next.last, next.height = now, height
	return next, nil
}
