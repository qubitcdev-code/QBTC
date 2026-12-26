package devnet

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"

	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
)

type voteCursor struct {
	next     int64
	seenOnly bool
}

// scan retries transport errors at the same height on the next poll. Invalid
// evidence fails the test immediately, even if a later height might pass.
func (c *voteCursor) scan(t *testing.T, latest int64, verifier *Verifier, address []byte, fetch func(int64) (*ctypes.ResultCommit, error)) (bool, error) {
	t.Helper()
	for c.next < latest || (c.next == latest && !c.seenOnly) {
		commit, err := fetch(c.next)
		if err != nil {
			return false, fmt.Errorf("commit at height %d: %w", c.next, err)
		}
		found, err := c.observe(verifier, address, commit)
		if err != nil {
			t.Fatal(err)
		}
		if found || c.seenOnly {
			return found, nil
		}
	}
	return false, nil
}

func (c *voteCursor) observe(verifier *Verifier, address []byte, result *ctypes.ResultCommit) (bool, error) {
	if result == nil {
		return false, fmt.Errorf("missing commit at height %d", c.next)
	}
	if err := verifier.VerifyCommit(c.next, &result.SignedHeader); err != nil {
		return false, fmt.Errorf("invalid commit at height %d: %w", c.next, err)
	}
	for _, signature := range result.Commit.Signatures {
		if signature.BlockIDFlag == types.BlockIDFlagCommit && bytes.Equal(signature.ValidatorAddress, address) {
			c.seenOnly = false
			return true, nil
		}
	}
	// A verified vote in the local quorum is sufficient. An omission
	// there is provisional until the successor supplies its LastCommit.
	c.seenOnly = !result.CanonicalCommit
	if !c.seenOnly {
		c.next++
	}
	return false, nil
}

func TestVoteCursorRevisitsTip(t *testing.T) {
	verifier, keys := verifierFixture(t)
	target := verifier.validators.Validators[3].Address
	const block = types.BlockIDFlagCommit
	all := [4]types.BlockIDFlag{block, block, block, block}
	votes := func(last types.BlockIDFlag, canonical bool) *ctypes.ResultCommit {
		flags := all
		flags[3] = last
		signed := signFixture(t, verifier, keys, flags)
		return &ctypes.ResultCommit{SignedHeader: *signed, CanonicalCommit: canonical}
	}
	cursor := voteCursor{next: 1}
	check := func(result *ctypes.ResultCommit, want bool, next int64, seenOnly bool) {
		t.Helper()
		found, err := cursor.observe(verifier, target, result)
		if err != nil || found != want || cursor.next != next || cursor.seenOnly != seenOnly {
			t.Fatalf("found=%t, cursor=%+v, error=%v", found, cursor, err)
		}
	}

	// A late fourth vote appears in the successor's commit for height one.
	tip := votes(types.BlockIDFlagAbsent, false)
	check(tip, false, 1, true)
	check(tip, false, 1, true)
	check(votes(block, true), true, 1, false)

	// Only a canonical omission lets the search move on. At the new
	// height a verified local block vote already proves participation.
	for _, flag := range []types.BlockIDFlag{types.BlockIDFlagAbsent, types.BlockIDFlagNil} {
		cursor = voteCursor{next: 1}
		check(votes(flag, false), false, 1, true)
		first := votes(flag, true)
		check(first, false, 2, false)
		header := *first.Header
		header.Height = 2
		header.LastBlockID = first.Commit.BlockID
		header.LastCommitHash = first.Commit.Hash()
		second := signFixtureHeader(t, verifier, keys, all, &header, first.Commit.BlockID.PartSetHeader)
		check(&ctypes.ResultCommit{SignedHeader: *second}, true, 2, false)
	}
}

func TestVoteCursorRejectsInvalidEvidence(t *testing.T) {
	verifier, keys := verifierFixture(t)
	const block = types.BlockIDFlagCommit
	makeCommit := func() *ctypes.ResultCommit {
		signed := signFixture(t, verifier, keys, [4]types.BlockIDFlag{block, block, block, block})
		return &ctypes.ResultCommit{SignedHeader: *signed}
	}
	badAddress := makeCommit()
	badAddress.Commit.Signatures[3].ValidatorAddress = verifier.validators.Validators[0].Address
	badSignature := makeCommit()
	corruptFourthSignature(badSignature.Commit)
	badSignature.CanonicalCommit = true
	for _, tc := range []struct {
		name   string
		result *ctypes.ResultCommit
		height int64
		slot   int
	}{
		{"missing result", nil, 1, 3},
		{"malformed commit", &ctypes.ResultCommit{}, 1, 3},
		{"wrong height", makeCommit(), 2, 3},
		{"wrong address", badAddress, 1, 3},
		{"invalid target signature", badSignature, 1, 3},
		{"invalid signature after target", badSignature, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cursor := voteCursor{next: tc.height, seenOnly: true}
			before := cursor
			target := verifier.validators.Validators[tc.slot].Address
			found, err := cursor.observe(verifier, target, tc.result)
			if err == nil || found || cursor != before {
				t.Fatalf("invalid evidence changed the search: found=%t cursor=%+v error=%v", found, cursor, err)
			}
		})
	}
}

func TestVoteCursorPollOrder(t *testing.T) {
	verifier, keys := verifierFixture(t)
	target := verifier.validators.Validators[3].Address
	const block = types.BlockIDFlagCommit
	one := signFixture(t, verifier, keys, [4]types.BlockIDFlag{block, block, block, types.BlockIDFlagAbsent})
	h := *one.Header
	h.Height, h.LastBlockID, h.LastCommitHash = 2, one.Commit.BlockID, one.Commit.Hash()
	two := signFixtureHeader(t, verifier, keys, [4]types.BlockIDFlag{block, block, block, block}, &h, one.Commit.BlockID.PartSetHeader)
	cursor := voteCursor{next: 1}
	var requested []int64
	fetch := func(height int64) (*ctypes.ResultCommit, error) {
		requested = append(requested, height)
		switch len(requested) {
		case 1:
			return &ctypes.ResultCommit{SignedHeader: *one}, nil
		case 2:
			return &ctypes.ResultCommit{SignedHeader: *one, CanonicalCommit: true}, nil
		default:
			return &ctypes.ResultCommit{SignedHeader: *two}, nil
		}
	}
	for _, latest := range []int64{1, 1, 2} {
		if latest == 2 {
			offline := errors.New("unavailable")
			before := cursor
			found, err := cursor.scan(t, latest, verifier, target, func(height int64) (*ctypes.ResultCommit, error) {
				if height != 1 {
					t.Fatalf("retried height %d", height)
				}
				return nil, offline
			})
			if found || !errors.Is(err, offline) || cursor != before {
				t.Fatalf("failed request changed cursor: found=%t, error=%v, cursor=%+v", found, err, cursor)
			}
		}
		found, err := cursor.scan(t, latest, verifier, target, fetch)
		if err != nil || found != (latest == 2) {
			t.Fatalf("tip %d, found=%t, error=%v", latest, found, err)
		}
	}
	if !slices.Equal(requested, []int64{1, 1, 2}) || cursor.next != 2 {
		t.Fatalf("requests %v, cursor %+v", requested, cursor)
	}
}
