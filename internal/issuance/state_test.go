package issuance

import (
	"testing"
	"time"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

var start = time.Date(2000, 2, 29, 0, 0, 0, 0, time.UTC)
var atom = utxo.AmountFromUint64
var equal = [4]int64{1, 1, 1, 1}

func fixture(p [4]int64) ([4]Validator, []Vote) {
	var set [4]Validator
	var votes []Vote
	for i, w := range p {
		v := Validator{[20]byte{byte(i + 1)}, utxo.Hash{byte(i + 5)}, w}
		set[i] = v
		votes = append(votes, Vote{v.Address, w, types.BlockIDFlagCommit})
	}
	return set, votes
}

func initial(t *testing.T, p [4]int64) (State, []Vote) {
	t.Helper()
	set, votes := fixture(p)
	s, err := New(start, set, []Grant{{utxo.Hash{1}, Security, atom(1)}})
	if err != nil {
		t.Fatal(err)
	}
	s, err = s.Advance(1, start, nil, atom(0))
	if err != nil {
		t.Fatal(err)
	}
	return s, votes
}

func TestBudgets(t *testing.T) {
	set, _ := fixture(equal)
	var grants []Grant
	for i, cap := range limits[:Reserve] {
		grants = append(grants, Grant{utxo.Hash{byte(i)}, Pool(i), cap})
	}
	s, err := New(start, set, grants)
	if err != nil || s.Audit(whole("20000000")) != nil {
		t.Fatal("maximum genesis", err)
	}
	for pool := Mining; pool <= Reserve+1; pool++ {
		if _, err := New(start, set, append(grants, Grant{utxo.Hash{20}, pool, atom(1)})); err == nil {
			t.Fatal("accepted excess", pool)
		}
	}
	for _, bad := range []Grant{grants[0], {utxo.Hash{20}, Mining, atom(0)}} {
		if _, err := New(start, set, []Grant{{grants[0].ID, Quiz, atom(1)}, bad}); err == nil {
			t.Fatal("duplicate or zero")
		}
	}
	s, err = s.Advance(1, start, nil, whole("20000000"))
	if err != nil || s.Audit(atom(0)) != nil {
		t.Fatal("burn", err)
	}
	_, votes := fixture(equal)
	after, err := s.Advance(2, start.Add(time.Second), votes, atom(0))
	if err != nil || after.Totals() != s.Totals() || after.Audit(atom(1)) == nil {
		t.Fatal("burn restored issuance or bad audit")
	}
}

func TestRewards(t *testing.T) {
	s, v := initial(t, equal)
	v[3].Flag = types.BlockIDFlagAbsent
	next, err := s.Advance(2, start.Add(time.Second), v, atom(1))
	want := atom(475334331155161)
	if err != nil || next.Totals().Rewards != [4]utxo.Amount{want, want, want, {}} || next.Audit(atom(1426002993465483)) != nil {
		t.Fatal(next, err)
	}
	broken := next
	broken.totals.Rewards[0] = atom(0)
	if broken.Audit(atom(1426002993465483)) == nil {
		t.Fatal("inconsistent rewards")
	}
	s, v = initial(t, [4]int64{4, 3, 2, 1})
	v[2].Flag = types.BlockIDFlagNil
	v[3].Flag = types.BlockIDFlagAbsent
	next, err = s.Advance(2, start.Add(time.Second), v, atom(0))
	if err != nil || next.Totals().Rewards != [4]utxo.Amount{atom(760534929848258), atom(570401197386193), {}, {}} {
		t.Fatal(next, err)
	}
}

func TestTime(t *testing.T) {
	s, v := initial(t, equal)
	end := time.Date(2100, 2, 28, 0, 0, 0, 0, time.UTC)
	if s.deadline != end {
		t.Fatal(s.deadline)
	}
	for seconds, want := range map[int]uint64{0: 0, 1: 1901337324620645, 2: 3802674649241290, 11: 19013373246206451} {
		got, err := s.delta(start.Add(time.Duration(seconds) * time.Second))
		if err != nil || got != atom(want) {
			t.Fatal(seconds, got, err)
		}
	}
	same, err := s.Advance(2, start.Add(time.Nanosecond), v, atom(0))
	if err != nil || same.Totals() != s.Totals() {
		t.Fatal("same second")
	}
	prior, err := same.Advance(3, end.Add(-time.Nanosecond), v, atom(0))
	if err != nil || prior.Totals() == same.Totals() {
		t.Fatal("prior")
	}
	for i, at := range []time.Time{end, end.Add(time.Second)} {
		next, err := prior.Advance(int64(4+i), at, v, atom(0))
		if err != nil || next.Totals() != prior.Totals() {
			t.Fatal("deadline")
		}
		prior = next
	}
	if _, err := prior.Advance(6, end.Add(time.Minute), nil, atom(0)); err == nil {
		t.Fatal("missing votes after cutoff")
	}
}

func TestInvalid(t *testing.T) {
	s, v := initial(t, [4]int64{2, 2, 1, 1})
	reject := func(h int64, at time.Time, votes []Vote, fee uint64) {
		t.Helper()
		got, err := s.Advance(h, at, votes, atom(fee))
		if err == nil || got != s {
			t.Fatal("invalid transition", h, at, votes, fee)
		}
	}
	at := start.Add(time.Second)
	reject(1, at, v, 0)
	reject(3, at, v, 0)
	reject(2, start, v, 0)
	reject(2, at, v, 2)
	reject(2, at, v[:3], 0)
	for _, bad := range []Vote{v[1], {v[0].Address, 3, v[0].Flag}, {v[0].Address, 2, 0}, {v[0].Address, 2, types.BlockIDFlagNil}} {
		copyVotes := append([]Vote(nil), v...)
		copyVotes[0] = bad
		reject(2, at, copyVotes, 0)
	}
	for _, powers := range [][4]int64{{0, 1, 1, 1}, {-1, 2, 3, 4}, {types.MaxTotalVotingPower, 1, 1, 1}} {
		set, _ := fixture(powers)
		if _, err := New(start, set, nil); err == nil {
			t.Fatal(powers)
		}
	}
	set, _ := fixture(equal)
	for _, at := range []time.Time{start.Add(time.Nanosecond), start.AddDate(7900, 0, 0)} {
		if _, err := New(at, set, nil); err == nil {
			t.Fatal(at)
		}
	}
	dup := set
	dup[0].Owner = set[1].Owner
	if _, err := New(start, dup, nil); err == nil {
		t.Fatal("duplicate owner")
	}
	dup = set
	dup[0].Address = set[1].Address
	if _, err := New(start, dup, nil); err == nil {
		t.Fatal("duplicate address")
	}
}

func TestCanonicalOrder(t *testing.T) {
	for _, powers := range [][4]int64{equal, {4, 3, 2, 1}} {
		set, votes := fixture(powers)
		set[0], set[1] = set[1], set[0]
		if _, err := New(start, set, nil); err == nil {
			t.Fatal("accepted noncanonical set", powers)
		}
		s, _ := initial(t, powers)
		votes[0], votes[1] = votes[1], votes[0]
		got, err := s.Advance(2, start.Add(time.Second), votes, atom(0))
		if err == nil || got != s {
			t.Fatal("accepted reordered votes", powers)
		}
	}
}

func TestNoCatchUp(t *testing.T) {
	s, v := initial(t, equal)
	v[3].Flag = types.BlockIDFlagNil
	next, err := s.Advance(2, start.Add(time.Second), v, atom(0))
	if err != nil {
		t.Fatal(err)
	}
	v[3].Flag = types.BlockIDFlagCommit
	last, err := next.Advance(3, start.Add(2*time.Second), v, atom(0))
	if err != nil || last.Totals().Rewards[3] != atom(475334331155161) || last.Totals().Rewards[0] != atom(950668662310322) {
		t.Fatal("missed share was redistributed", err)
	}
	if got, err := last.Advance(3, start.Add(2*time.Second), v, atom(0)); err == nil || got != last {
		t.Fatal("duplicate reward")
	}
}

func TestPartialGenesisAndGap(t *testing.T) {
	set, v := fixture(equal)
	s, err := New(start, set, []Grant{{utxo.Hash{1}, Security, whole("3000000")}})
	if err != nil {
		t.Fatal(err)
	}
	s, err = s.Advance(1, start, nil, atom(0))
	if err != nil {
		t.Fatal(err)
	}
	at := start.Add(11 * time.Second)
	if delta, err := s.delta(at); err != nil || delta != atom(9506686623103226) {
		t.Fatal(delta, err)
	}
	s, err = s.Advance(2, at, v, atom(0))
	if err != nil || s.Totals().Rewards[0] != atom(2376671655775806) {
		t.Fatal(s.Totals(), err)
	}
	next, err := s.Advance(3, at.Add(time.Second), v, atom(0))
	if err != nil {
		t.Fatal(err)
	}
	gain, err := next.Totals().Rewards[0].Sub(s.Totals().Rewards[0])
	if err != nil || gain != atom(237667165577580) {
		t.Fatal(gain, err)
	}
}

func TestMaximumPower(t *testing.T) {
	s, v := initial(t, [4]int64{types.MaxTotalVotingPower - 3, 1, 1, 1})
	next, err := s.Advance(2, start.Add(time.Second), v, atom(0))
	if err != nil || next.Totals().Rewards != [4]utxo.Amount{atom(1901337324620644)} {
		t.Fatal(next.Totals(), err)
	}
}
