package qclaims_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
)

var atom = utxo.AmountFromUint64

type fixture struct {
	network utxo.Hash
	owners  [4]utxo.Hash
	keys    [4]*mldsa65.PrivateKey
}

func example() fixture {
	var f fixture
	for i := range f.network {
		f.network[i] = byte(i)
	}
	for i := range f.owners {
		pub, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{byte(i + 1)})
		var key [mldsa65.PublicKeySize]byte
		pub.Pack(&key)
		f.owners[i], f.keys[i] = utxo.OwnerID(key), sk
	}
	return f
}

func (f fixture) sign(t *testing.T, slot byte, old, target utxo.Amount) []byte {
	t.Helper()
	raw, err := qclaims.Sign(f.keys[slot], f.network, slot, old, target)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSignedVector(t *testing.T) {
	f := example()
	old, err := utxo.ParseAmount("18446744073709551617")
	if err != nil {
		t.Fatal(err)
	}
	target, err := old.Add(atom(9))
	if err != nil {
		t.Fatal(err)
	}
	raw := f.sign(t, 3, old, target)
	const body = "51524332000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f03010000000000000001000000000000000a000000000000000100000000000000"
	if len(raw) != 5330 || hex.EncodeToString(raw[:69]) != body {
		t.Fatal("wire layout")
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(raw)); got != "f3ab91ed5254b30efe1a24951fd89916db0b344661714a957dde39d1a4ad2a89" {
		t.Fatal("signed wire hash", got)
	}
	digest, err := hex.DecodeString("eb32b9c85d2f18b59fe2a909e18ab6cebc22e1369563701db068bbb331e87111")
	if err != nil || !mldsa65.Verify(f.keys[3].Public().(*mldsa65.PublicKey), digest, []byte("QBTC/QNR2"), raw[69+1952:]) {
		t.Fatal("signature domain")
	}
	var c qclaims.Counters
	var totals issuance.Totals
	c.Redeemed[3], c.Fees[3], totals.Burned, totals.Rewards[3] = old, atom(9), atom(9), old
	b := qclaims.New(f.network, 45, f.owners, c, totals)
	out, err := b.Accept(raw)
	if err != nil || out.First != 46 || out.Owner != f.owners[3] || out.Value != atom(8) ||
		hex.EncodeToString(out.ID[:]) != "5f8d9df15df39c93e14dcd2fa892c5eb91387cd9156d56fe913aac37d91dd263" {
		t.Fatal(out, err)
	}
}

func reject(t *testing.T, b *qclaims.Batch, raw []byte) {
	t.Helper()
	before := *b
	if out, err := b.Accept(raw); err == nil || out != (qclaims.Output{}) || *b != before {
		t.Fatal("expected atomic rejection", out, err)
	}
}

func TestRejectionsAndNextHeight(t *testing.T) {
	f := example()
	var totals issuance.Totals
	totals.Rewards[0] = atom(10)
	b := qclaims.New(f.network, 3, f.owners, qclaims.Counters{}, totals)
	first := f.sign(t, 0, atom(0), atom(4))
	mutate := func(i int, v byte) []byte {
		r := bytes.Clone(first)
		r[i] = v
		return r
	}
	foreign := f
	foreign.network[0]++
	other := f
	other.keys[0] = f.keys[1]
	for name, raw := range map[string][]byte{
		"truncated": first[:len(first)-1], "trailing": append(bytes.Clone(first), 0),
		"magic": mutate(0, 0), "slot": mutate(36, 4), "changed target": mutate(53, 5),
		"signature": mutate(5329, first[5329]^1), "overflow": mutate(68, 255),
		"wrong network":    foreign.sign(t, 0, atom(0), atom(4)),
		"wrong signer":     other.sign(t, 0, atom(0), atom(4)),
		"future watermark": f.sign(t, 0, atom(1), atom(4)),
		"zero":             f.sign(t, 0, atom(0), atom(0)), "dust": f.sign(t, 0, atom(0), atom(1)),
		"overdraw": f.sign(t, 0, atom(0), atom(11)),
	} {
		t.Run(name, func(t *testing.T) { reject(t, &b, raw) })
	}
	for _, h := range []int64{0, math.MaxInt64} {
		bad := qclaims.New(f.network, h, f.owners, qclaims.Counters{}, totals)
		reject(t, &bad, first)
	}
	if _, err := b.Accept(first); err != nil {
		t.Fatal(err)
	}
	second := f.sign(t, 0, atom(4), atom(10))
	reject(t, &b, first)
	reject(t, &b, second)
	c, burn := b.Result()
	if burn != atom(1) || c.Redeemed[0] != atom(4) {
		t.Fatal("first claim accounting")
	}
	next := qclaims.New(f.network, 4, f.owners, c, totals)
	reject(t, &next, first)
	reject(t, &next, f.sign(t, 0, atom(0), atom(8)))
	reject(t, &next, f.sign(t, 0, atom(4), atom(2)))
	if out, err := next.Accept(second); err != nil || out.Value != atom(5) {
		t.Fatal(out, err)
	}
}

func TestFourSlotsAndCounterBounds(t *testing.T) {
	f := example()
	var totals issuance.Totals
	var c qclaims.Counters
	for i := range c.Fees {
		c.Fees[i] = atom(2)
	}
	totals.Burned = atom(7)
	if _, err := c.Outstanding(totals); err == nil {
		t.Fatal("fee credits above burns")
	}
	totals.Burned = atom(8)
	b := qclaims.New(f.network, 9, f.owners, c, totals)
	for i := range c.Fees {
		out, err := b.Accept(f.sign(t, byte(i), atom(0), atom(2)))
		if err != nil || out.Value != atom(1) || out.Owner != f.owners[i] {
			t.Fatal(i, out, err)
		}
	}
	got, burn := b.Result()
	left, err := got.Outstanding(totals)
	if err != nil || !left.IsZero() || burn != atom(4) || got.Redeemed != c.Fees {
		t.Fatal("all slots", err)
	}
	got.Redeemed[1] = atom(3)
	if _, err := got.Outstanding(totals); err == nil {
		t.Fatal("overdrawn watermark")
	}
	totals.Rewards[0] = utxo.MaxAmount()
	if _, err := c.Outstanding(totals); err == nil {
		t.Fatal("credit overflow")
	}
}

func TestEmptyBlocksAndPostExpiryClaim(t *testing.T) {
	f := example()
	start := time.Date(2000, 2, 29, 0, 0, 0, 0, time.UTC)
	end := time.Date(2100, 2, 28, 0, 0, 0, 0, time.UTC)
	var validators [4]issuance.Validator
	var votes []issuance.Vote
	for i, owner := range f.owners {
		address := [20]byte{byte(i + 1)}
		validators[i] = issuance.Validator{Address: address, Owner: owner, Power: 1}
		votes = append(votes, issuance.Vote{Address: address, Power: 1, Flag: types.BlockIDFlagCommit})
	}
	live := atom(100)
	ledger, err := issuance.New(start, validators, []issuance.Grant{{ID: utxo.Hash{1}, Pool: issuance.Mining, Value: live}})
	if err != nil {
		t.Fatal(err)
	}
	var c qclaims.Counters
	audit := func() {
		t.Helper()
		unclaimed, err := c.Outstanding(ledger.Totals())
		if err != nil {
			t.Fatal(err)
		}
		accounted, err := live.Add(unclaimed)
		if err != nil || ledger.Audit(accounted) != nil {
			t.Fatal("supply mismatch", err)
		}
	}
	ledger, err = ledger.Advance(1, start, nil, atom(0))
	if err != nil {
		t.Fatal(err)
	}
	for h := int64(2); h <= 10001; h++ {
		// Only cumulative subsidy changes. The single genesis output stays intact.
		b := qclaims.New(f.network, h, f.owners, c, ledger.Totals())
		next, burn := b.Result()
		if next != c || !burn.IsZero() {
			t.Fatal("empty batch", h)
		}
		ledger, err = ledger.Advance(h, start.Add(time.Duration(h-1)*10*time.Second), votes, burn)
		if err != nil {
			t.Fatal(h, err)
		}
		audit()
	}
	before := ledger.Totals()
	ledger, err = ledger.Advance(10002, end, votes, atom(0))
	if err != nil || ledger.Totals() != before {
		t.Fatal("deadline", err)
	}
	b := qclaims.New(f.network, 10003, f.owners, c, before)
	raw := f.sign(t, 0, atom(0), before.Rewards[0])
	out, err := b.Accept(raw)
	if err != nil || out.First != 10004 {
		t.Fatal(out, err)
	}
	live, err = live.Add(out.Value)
	if err != nil {
		t.Fatal(err)
	}
	c, burn := b.Result()
	ledger, err = ledger.Advance(10003, end.Add(time.Second), votes, burn)
	before.Burned = atom(1)
	if err != nil || ledger.Totals() != before {
		t.Fatal("post-expiry issuance or burn", err)
	}
	audit()
	replay := qclaims.New(f.network, 10004, f.owners, c, ledger.Totals())
	reject(t, &replay, raw)
}
