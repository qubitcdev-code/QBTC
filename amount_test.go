package utxo

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"testing"
)

func TestAmountEncoding(t *testing.T) {
	for _, tc := range []struct{ atomic, coins string }{
		{"0", "0"},
		{"1", "0.000000000000000001"},
		{"1000000000000000000", "1"},
		{"100000000000000000000", "100"},
		{"18446744073709551616", "18.446744073709551616"},
		{"92233720368547758070000000000", "92233720368.54775807"},
	} {
		t.Run(tc.atomic, func(t *testing.T) {
			want, err := ParseAmount(tc.atomic)
			if err != nil || want.String() != tc.atomic {
				t.Fatalf("atomic encoding: %v, %v", want, err)
			}
			if coins, err := ParseQBTC(tc.coins); err != nil || coins != want || want.QBTCString() != tc.coins {
				t.Fatalf("QBTC encoding: %v, %v", coins, err)
			}
			encoded := want.appendLE(nil)
			if len(encoded) != 16 || readAmountLE(encoded) != want {
				t.Fatalf("wire encoding did not round-trip: %x", encoded)
			}
			raw, err := json.Marshal(want)
			var result Amount
			if err != nil || string(raw) != `"`+tc.atomic+`"` || json.Unmarshal(raw, &result) != nil || result != want {
				t.Fatalf("JSON encoding did not round-trip: %s, %v", raw, err)
			}
		})
	}
	if encoded := (Amount{hi: 1}).appendLE(nil); !bytes.Equal(encoded, []byte{0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("unexpected uint128 byte order: %x", encoded)
	}

	for _, text := range []string{"", "00", "+1", "-1", " 1", "1 ", "1e6", "0.1", "92233720368547758070000000001"} {
		if _, err := ParseAmount(text); !errors.Is(err, ErrAmount) {
			t.Errorf("accepted malformed or out-of-range atomic amount %q: %v", text, err)
		}
	}
	for _, text := range []string{"1.0000000000000000000", "0.0000000000000000001", ".1", "1.", "00.1", "1e6", "-1", "92233720368.547758070000000001"} {
		if _, err := ParseQBTC(text); !errors.Is(err, ErrAmount) {
			t.Errorf("accepted malformed or out-of-range QBTC amount %q: %v", text, err)
		}
	}
	for _, raw := range []string{`1`, `1.5`, `null`, `"01"`, `"1e6"`, `"1.5"`, `"+1"`} {
		result := MaxAmount()
		if err := json.Unmarshal([]byte(raw), &result); err == nil || result != MaxAmount() {
			t.Errorf("invalid JSON amount changed destination: %s", raw)
		}
	}
}

func TestAmountArithmetic(t *testing.T) {
	one := AmountFromUint64(1)
	low := AmountFromUint64(math.MaxUint64)
	high := Amount{hi: 1}
	if sum, err := low.Add(one); err != nil || sum != high {
		t.Fatalf("uint64 carry: %v, %v", sum, err)
	}
	if difference, err := high.Sub(one); err != nil || difference != low {
		t.Fatalf("uint64 borrow: %v, %v", difference, err)
	}
	for _, check := range []struct {
		name  string
		value Amount
	}{
		{"protocol bound", MaxAmount()},
		{"128-bit overflow", Amount{lo: math.MaxUint64, hi: math.MaxUint64}},
	} {
		if _, err := check.value.Add(one); !errors.Is(err, ErrAmount) {
			t.Errorf("%s: %v", check.name, err)
		}
	}
	if _, err := (Amount{}).Sub(one); !errors.Is(err, ErrAmount) {
		t.Fatalf("accepted subtraction underflow: %v", err)
	}
}
