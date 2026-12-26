package qledger

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

func TestCoinBytes(t *testing.T) {
	c := Coin{Value: utxo.MaxAmount(), Owner: utxo.Hash{3}, First: math.MaxInt64}
	encoded := c.encode()
	if got, err := decodeCoin(encoded); err != nil || got != c {
		t.Fatalf("round trip: %v %v", got, err)
	}
	for _, raw := range [][]byte{
		encoded[:56], append(bytes.Clone(encoded), 0), Coin{First: 1}.encode(),
		Coin{Value: c.Value}.encode(), Coin{Value: c.Value, First: -1}.encode(),
		append(bytes.Repeat([]byte{0xff}, 16), encoded[16:]...),
		append(append(bytes.Clone(encoded[:16]), 2), encoded[17:]...),
	} {
		if _, err := decodeCoin(raw); err == nil {
			t.Fatalf("accepted malformed coin %x", raw)
		}
	}
}

func TestCoinAmountLayout(t *testing.T) {
	amount, err := utxo.ParseQBTC("1.000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	coin := Coin{Value: amount, Owner: utxo.Hash{0: 7, 31: 9}, First: 0x0102}
	want := [57]byte{
		0x01, 0x00, 0x64, 0xa7, 0xb3, 0xb6, 0xe0, 0x0d,
		16: utxo.ConditionMLDSA65, 17: 7, 48: 9, 49: 2, 50: 1,
	}
	if got := coin.encode(); !bytes.Equal(got, want[:]) {
		t.Fatalf("encoded coin %x, want %x", got, want)
	}
	if got, err := decodeCoin(want[:]); err != nil || got != coin {
		t.Fatalf("decoded coin %v, %v, want %v", got, err, coin)
	}
	clear(want[:16])
	if _, err := decodeCoin(want[:]); !errors.Is(err, errInvalid) {
		t.Fatalf("zero coin returned %v", err)
	}
}

func TestQNR2Transfer(t *testing.T) {
	units := utxo.AmountFromUint64
	network, to := utxo.Hash{1}, utxo.Hash{2}
	p := utxo.Outpoint{TxID: utxo.Hash{3}, Index: 4}
	pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{5})
	var packed [mldsa65.PublicKeySize]byte
	pk.Pack(&packed)
	c := Coin{Value: units(100), Owner: utxo.OwnerID(packed), First: 8}
	raw, err := SignOne(sk, network, p, c, to, units(8))
	if err != nil {
		t.Fatal(err)
	}
	var id utxo.Hash
	var created []Coin
	var spent []utxo.Outpoint
	lookup := func(point utxo.Outpoint) (Coin, error) {
		if point != p {
			return Coin{}, utxo.ErrInput
		}
		return c, nil
	}
	spend := func(point utxo.Outpoint) { spent = append(spent, point) }
	create := func(got utxo.Hash, out []Coin) error {
		if got == id {
			return utxo.ErrOutpoint
		}
		id, created = got, out
		return nil
	}
	remaining := 1
	fee, err := transfer(raw, network, 8, &remaining, lookup, spend, create)
	if err != nil || fee != units(8) || remaining != 0 || !slices.Equal(spent, []utxo.Outpoint{p}) || !slices.Equal(created, []Coin{{Value: units(92), Owner: to, First: 8}}) {
		t.Fatalf("wrong effects: %v %s %d %v %v", err, fee, remaining, spent, created)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != "08767713505b50d8d2b3ba09c195282815275948767012ae292d73b02087482b" || fmt.Sprintf("%x", id) != "5c1df3f69e8b6a382f526c0f449d5c5feb1d96cdab958d8494242db4cd708cad" {
		t.Fatalf("wire hash %x, ID %x", sha256.Sum256(raw), id)
	}
	if _, err := utxo.DecodeTransaction(raw); err == nil {
		t.Fatal("ordinary v2 accepted QNR2")
	}
	for _, charge := range []uint64{0, 100, 101} {
		if _, err := SignOne(sk, network, p, c, to, units(charge)); !errors.Is(err, utxo.ErrAmount) {
			t.Fatal("invalid fee")
		}
	}
	_, other := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{6})
	if _, err := SignOne(other, network, p, c, to, units(1)); !errors.Is(err, utxo.ErrAuthorization) {
		t.Fatal("foreign signer")
	}

	changed := c
	changed.First--
	for _, tc := range []struct {
		name   string
		wire   []byte
		net    utxo.Hash
		height int64
		budget int
		find   func(utxo.Outpoint) (Coin, error)
		want   error
	}{
		{"collision", raw, network, 8, 1, lookup, utxo.ErrOutpoint},
		{"lock", raw, network, 7, 1, lookup, utxo.ErrInput},
		{"missing", raw, network, 8, 1, func(utxo.Outpoint) (Coin, error) { return Coin{}, utxo.ErrInput }, utxo.ErrInput},
		{"changed coin", raw, network, 8, 1, func(utxo.Outpoint) (Coin, error) { return changed, nil }, utxo.ErrAuthorization},
		{"network", raw, to, 8, 1, lookup, utxo.ErrNetwork},
		{"budget", raw, network, 8, 0, lookup, utxo.ErrBlockLimit},
		{"trailing", append(bytes.Clone(raw), 0), network, 8, 1, lookup, utxo.ErrEncoding},
		{"QNR1", append([]byte("QNR1"), raw[4:]...), network, 8, 1, lookup, utxo.ErrEncoding},
		{"v2", raw[4:], network, 8, 1, lookup, utxo.ErrEncoding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left := tc.budget
			spent = nil
			fee, err := transfer(tc.wire, tc.net, tc.height, &left, tc.find, spend, create)
			if !errors.Is(err, tc.want) || !fee.IsZero() || left != tc.budget || (len(spent) != 0 && tc.want != utxo.ErrOutpoint) {
				t.Fatalf("unexpected result %v, fee %s, remaining %d, spent %v", err, fee, left, spent)
			}
		})
	}
}

func TestQNR2TransferPositions(t *testing.T) {
	units := utxo.AmountFromUint64
	network := utxo.Hash{1}
	pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{9})
	var packed [mldsa65.PublicKeySize]byte
	pk.Pack(&packed)
	owner := utxo.OwnerID(packed)
	p, q := utxo.Outpoint{TxID: utxo.Hash{2}}, utxo.Outpoint{TxID: utxo.Hash{2}, Index: 1}
	for _, tc := range []struct {
		name          string
		second        utxo.Outpoint
		index         uint32
		context       string
		input, output utxo.Amount
		want          error
	}{
		{"valid", q, 1, "QBTC/QNR2", units(5), units(9), nil},
		{"wrong position", q, 0, "QBTC/QNR2", units(5), units(9), utxo.ErrAuthorization},
		{"QNR1 context", q, 1, "QBTC/QNR1", units(5), units(9), utxo.ErrAuthorization},
		{"duplicate", p, 1, "QBTC/QNR2", units(5), units(9), utxo.ErrInput},
		{"overflow", q, 1, "QBTC/QNR2", utxo.MaxAmount(), units(9), utxo.ErrAmount},
		{"zero output", q, 1, "QBTC/QNR2", units(5), units(0), utxo.ErrAmount},
		{"zero fee", q, 1, "QBTC/QNR2", units(5), units(10), utxo.ErrAmount},
		{"overspend", q, 1, "QBTC/QNR2", units(5), units(11), utxo.ErrAmount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			coin := Coin{Value: tc.input, Owner: owner, First: 1}
			b := utxo.Body{NetworkID: network, Inputs: []utxo.Outpoint{p, tc.second}, Outputs: []utxo.Output{{Amount: tc.output, ConditionType: utxo.ConditionMLDSA65, OwnerID: owner}}}
			body, err := utxo.EncodeBody(b)
			if err != nil {
				t.Fatal(err)
			}
			body = append([]byte("QNR2"), body...)
			raw := bytes.Clone(body)
			for _, index := range []uint32{0, tc.index} {
				d := spendDigest(body, index, coin)
				var sig [mldsa65.SignatureSize]byte
				if err := mldsa65.SignTo(sk, d[:], []byte(tc.context), false, sig[:]); err != nil {
					t.Fatal(err)
				}
				raw = append(append(raw, packed[:]...), sig[:]...)
			}
			remaining, spends, creates := 2, 0, 0
			fee, err := transfer(raw, network, 1, &remaining,
				func(utxo.Outpoint) (Coin, error) { return coin, nil },
				func(utxo.Outpoint) { spends++ },
				func(utxo.Hash, []Coin) error { creates++; return nil })
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want == nil {
				if fee != units(1) || remaining != 0 || spends != 2 || creates != 1 {
					t.Fatal("unexpected transfer effects")
				}
			} else if !fee.IsZero() || remaining != 2 || spends != 0 || creates != 0 {
				t.Fatal("applied invalid transfer")
			}
		})
	}
}
