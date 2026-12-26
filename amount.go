package utxo

import (
	"encoding/binary"
	"encoding/json"
	"math/big"
	"math/bits"
	"strings"
)

const (
	AtomicUnitsPerQBTC = 1_000_000_000_000_000_000
	DecimalPlaces      = 18
	amountSize         = 16
	maxAtomicAmount    = 92_233_720_368_547_758_070_000_000_000
	maxAmountDigits    = 29
)

// Amount stores a monetary value in atomic units. Its zero value is zero.
type Amount struct {
	lo, hi uint64
}

// MaxAmount returns the protocol's checked monetary bound in atomic units.
func MaxAmount() Amount {
	return Amount{lo: maxAtomicAmount & (1<<64 - 1), hi: maxAtomicAmount >> 64}
}

// AmountFromUint64 represents an exact number of atomic units.
func AmountFromUint64(units uint64) Amount { return Amount{lo: units} }

func (a Amount) IsZero() bool { return a == Amount{} }

// Cmp compares two exact monetary values.
func (a Amount) Cmp(b Amount) int {
	switch {
	case a.hi < b.hi || (a.hi == b.hi && a.lo < b.lo):
		return -1
	case a == b:
		return 0
	default:
		return 1
	}
}

// Add rejects both machine overflow and sums above the protocol bound.
func (a Amount) Add(b Amount) (Amount, error) {
	lo, carry := bits.Add64(a.lo, b.lo, 0)
	hi, overflow := bits.Add64(a.hi, b.hi, carry)
	sum := Amount{lo, hi}
	if overflow != 0 || sum.Cmp(MaxAmount()) > 0 {
		return Amount{}, ErrAmount
	}
	return sum, nil
}

// Sub rejects underflow and amounts outside the protocol bound.
func (a Amount) Sub(b Amount) (Amount, error) {
	lo, borrow := bits.Sub64(a.lo, b.lo, 0)
	hi, underflow := bits.Sub64(a.hi, b.hi, borrow)
	if underflow != 0 || a.Cmp(MaxAmount()) > 0 {
		return Amount{}, ErrAmount
	}
	return Amount{lo, hi}, nil
}

// ParseAmount accepts a canonical decimal string in atomic units.
func ParseAmount(text string) (Amount, error) {
	if len(text) > maxAmountDigits || !decimalDigits(text) || (len(text) > 1 && text[0] == '0') {
		return Amount{}, ErrAmount
	}
	n, _ := new(big.Int).SetString(text, 10)
	var raw [amountSize]byte
	n.FillBytes(raw[:])
	amount := Amount{lo: binary.BigEndian.Uint64(raw[8:]), hi: binary.BigEndian.Uint64(raw[:8])}
	if amount.Cmp(MaxAmount()) > 0 {
		return Amount{}, ErrAmount
	}
	return amount, nil
}

// ParseQBTC converts an unsigned decimal QBTC value without rounding.
func ParseQBTC(text string) (Amount, error) {
	whole, fraction, hasPoint := strings.Cut(text, ".")
	if len(whole) > maxAmountDigits-DecimalPlaces || !decimalDigits(whole) || (len(whole) > 1 && whole[0] == '0') ||
		(hasPoint && (len(fraction) > DecimalPlaces || !decimalDigits(fraction))) {
		return Amount{}, ErrAmount
	}
	units := strings.TrimLeft(whole+fraction+strings.Repeat("0", DecimalPlaces-len(fraction)), "0")
	if units == "" {
		units = "0"
	}
	return ParseAmount(units)
}

// String returns the canonical decimal string in atomic units.
func (a Amount) String() string {
	var raw [amountSize]byte
	binary.BigEndian.PutUint64(raw[:8], a.hi)
	binary.BigEndian.PutUint64(raw[8:], a.lo)
	return new(big.Int).SetBytes(raw[:]).String()
}

// QBTCString formats a value in QBTC with at most 18 decimal places.
func (a Amount) QBTCString() string {
	units := a.String()
	if len(units) <= DecimalPlaces {
		units = strings.Repeat("0", DecimalPlaces+1-len(units)) + units
	}
	point := len(units) - DecimalPlaces
	fraction := strings.TrimRight(units[point:], "0")
	if fraction == "" {
		return units[:point]
	}
	return units[:point] + "." + fraction
}

func (a Amount) MarshalJSON() ([]byte, error) {
	if a.Cmp(MaxAmount()) > 0 {
		return nil, ErrAmount
	}
	return json.Marshal(a.String())
}

func (a *Amount) UnmarshalJSON(raw []byte) error {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return err
	}
	value, err := ParseAmount(text)
	if err == nil {
		*a = value
	}
	return err
}

// AtomicBytesLE encodes the exact atomic units in the fixed-width
// little-endian representation used by wire version 2. Like the wire
// encoder, it preserves the bits even for an unvalidated transaction.
func (a Amount) AtomicBytesLE() [amountSize]byte {
	var out [amountSize]byte
	return [amountSize]byte(a.appendLE(out[:0]))
}

// AmountFromAtomicBytesLE decodes fixed-width atomic units and rejects
// values above the protocol limit.
func AmountFromAtomicBytesLE(raw [amountSize]byte) (Amount, error) {
	a := readAmountLE(raw[:])
	if a.Cmp(MaxAmount()) > 0 {
		return Amount{}, ErrAmount
	}
	return a, nil
}

func (a Amount) appendLE(raw []byte) []byte {
	raw = binary.LittleEndian.AppendUint64(raw, a.lo)
	return binary.LittleEndian.AppendUint64(raw, a.hi)
}

func readAmountLE(raw []byte) Amount {
	return Amount{lo: binary.LittleEndian.Uint64(raw[:8]), hi: binary.LittleEndian.Uint64(raw[8:16])}
}

func decimalDigits(text string) bool {
	if len(text) == 0 {
		return false
	}
	for i := range len(text) {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}
