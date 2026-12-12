package assetlab

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
)

func planPoint(id byte, index uint32) utxo.Outpoint {
	return utxo.Outpoint{TxID: utxo.Hash{id}, Index: index}
}

func TestPlanSelection(t *testing.T) {
	owner, key := labIdentity(91)
	other, _ := labIdentity(92)
	native, asset, second := utxo.Hash{}, utxo.Hash{12}, utxo.Hash{13}
	n := utxo.AmountFromUint64
	s := &State{Network: utxo.Hash{41}, GenesisSupply: n(78),
		Assets: map[utxo.Hash]utxo.Amount{asset: n(71), second: n(8)},
		Outputs: map[utxo.Outpoint]Output{
			planPoint(1, 1):   {native, owner, n(7)},
			planPoint(1, 256): {native, owner, n(7)},
			planPoint(2, 0):   {native, owner, n(7)},
			planPoint(3, 0):   {native, owner, n(11)},
			planPoint(4, 0):   {native, owner, n(6)},
			planPoint(5, 0):   {native, other, n(40)},
			planPoint(6, 1):   {asset, owner, n(7)},
			planPoint(6, 256): {asset, owner, n(7)},
			planPoint(7, 0):   {asset, owner, n(7)},
			planPoint(8, 0):   {asset, owner, n(10)},
			planPoint(9, 0):   {asset, owner, n(4)},
			planPoint(10, 0):  {asset, other, n(36)},
			planPoint(11, 0):  {second, owner, n(8)},
		},
	}
	before := s.AppHash()
	for _, tc := range []struct {
		name    string
		request Body
		native  utxo.Outpoint
		change  uint64
		tokens  []utxo.Outpoint
	}{
		{"issue exact fee", Body{Op: Issue, Recipient: owner, Quantity: utxo.MaxAmount(), Fee: n(7)}, planPoint(1, 1), 0, nil},
		{"smallest singles", Body{Op: Transfer, Asset: asset, Recipient: other, Quantity: n(1), Fee: n(1)}, planPoint(4, 0), 5, []utxo.Outpoint{planPoint(9, 0)}},
		{"single tie", Body{Op: Transfer, Asset: asset, Recipient: owner, Quantity: n(6), Fee: n(7)}, planPoint(1, 1), 0, []utxo.Outpoint{planPoint(6, 1)}},
		{"only requested asset", Body{Op: Transfer, Asset: asset, Recipient: other, Quantity: n(8), Fee: n(10)}, planPoint(3, 0), 1, []utxo.Outpoint{planPoint(8, 0)}},
		{"second asset", Body{Op: Transfer, Asset: second, Recipient: other, Quantity: n(8), Fee: n(11)}, planPoint(3, 0), 0, []utxo.Outpoint{planPoint(11, 0)}},
		{"largest first", Body{Op: Transfer, Asset: asset, Recipient: other, Quantity: n(17), Fee: n(7)}, planPoint(1, 1), 0, []utxo.Outpoint{planPoint(8, 0), planPoint(6, 1)}},
		{"multi tie", Body{Op: Transfer, Asset: asset, Recipient: other, Quantity: n(25), Fee: n(7)}, planPoint(1, 1), 0, []utxo.Outpoint{planPoint(8, 0), planPoint(6, 1), planPoint(6, 256), planPoint(7, 0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.request
			want.Network, want.Native, want.Change, want.Tokens = s.Network, tc.native, n(tc.change), tc.tokens
			for range 10 {
				got, err := s.Plan(owner, tc.request)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("got %+v, error %v, want %+v", got, err, want)
				}
			}
			raw, _ := signedOperation(t, want, key)
			candidate := *s
			if err := candidate.ApplyBlock(1, [][]byte{raw}); err != nil {
				t.Fatalf("planned operation failed: %v", err)
			}
		})
	}
	if s.AppHash() != before {
		t.Fatal("planning changed the source ledger")
	}
}

func TestPlanRejectsInvalidRequest(t *testing.T) {
	owner, _ := labIdentity(93)
	other, _ := labIdentity(94)
	asset := utxo.Hash{5}
	n := utxo.AmountFromUint64
	s := &State{Network: utxo.Hash{3}, GenesisSupply: n(15), Assets: map[utxo.Hash]utxo.Amount{asset: n(10)},
		Outputs: map[utxo.Outpoint]Output{
			planPoint(1, 0): {Owner: owner, Amount: n(3)}, planPoint(1, 1): {Owner: owner, Amount: n(3)},
			planPoint(2, 0): {Owner: other, Amount: n(9)}, planPoint(3, 1): {asset, owner, n(4)}, planPoint(4, 1): {asset, other, n(6)},
		}}
	before := s.AppHash()
	valid := Body{Op: Transfer, Asset: asset, Recipient: other, Quantity: n(4), Fee: n(3)}
	if _, err := s.Plan(owner, valid); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Body){
		"wrong network":             func(b *Body) { b.Network = utxo.Hash{22} },
		"prefilled network":         func(b *Body) { b.Network = s.Network },
		"prefilled change":          func(b *Body) { b.Change = n(1) },
		"prefilled native":          func(b *Body) { b.Native = planPoint(1, 0) },
		"prefilled tokens":          func(b *Body) { b.Tokens = []utxo.Outpoint{planPoint(3, 1)} },
		"unknown operation":         func(b *Body) { b.Op = 3 },
		"unknown asset":             func(b *Body) { b.Asset = utxo.Hash{99} },
		"missing asset":             func(b *Body) { b.Asset = utxo.Hash{} },
		"missing recipient":         func(b *Body) { b.Recipient = utxo.Hash{} },
		"zero quantity":             func(b *Body) { b.Quantity = utxo.Amount{} },
		"zero fee":                  func(b *Body) { b.Fee = utxo.Amount{} },
		"fragmented native funds":   func(b *Body) { b.Fee = n(4) },
		"insufficient owned tokens": func(b *Body) { b.Quantity = n(5) },
		"issue for another owner":   func(b *Body) { b.Op = Issue; b.Asset = utxo.Hash{} },
		"issue with asset":          func(b *Body) { b.Op = Issue; b.Recipient = owner },
	} {
		t.Run(name, func(t *testing.T) {
			b := valid
			mutate(&b)
			got, err := s.Plan(owner, b)
			if err == nil || !reflect.DeepEqual(got, Body{}) {
				t.Fatalf("expected no plan, got %+v, error %v", got, err)
			}
			if name == "wrong network" && !errors.Is(err, utxo.ErrNetwork) {
				t.Fatalf("wrong network error: %v", err)
			}
		})
	}
	if s.AppHash() != before {
		t.Fatal("rejected request changed state")
	}
}

func TestPlanTokenInputLimit(t *testing.T) {
	owner, _ := labIdentity(95)
	asset := utxo.Hash{9}
	n := utxo.AmountFromUint64
	s := &State{Network: utxo.Hash{42}, GenesisSupply: utxo.MaxAmount(), Assets: map[utxo.Hash]utxo.Amount{asset: n(17)},
		Outputs: map[utxo.Outpoint]Output{planPoint(1, 0): {Owner: owner, Amount: utxo.MaxAmount()}}}
	var points []utxo.Outpoint
	for i := range 17 {
		p := planPoint(2, uint32(i))
		points = append(points, p)
		s.Outputs[p] = Output{asset, owner, n(1)}
	}
	b := Body{Op: Transfer, Asset: asset, Recipient: owner, Quantity: n(16), Fee: n(1)}
	got, err := s.Plan(owner, b)
	if err != nil || !slices.Equal(got.Tokens, points[:16]) || got.Change.String() != "92233720368547758069999999999" {
		t.Fatalf("unexpected selection at limit: %+v, error %v", got, err)
	}
	b.Quantity = n(17)
	if _, err := s.Plan(owner, b); err == nil || !strings.Contains(err.Error(), "16") {
		t.Fatalf("expected token input limit, got %v", err)
	}
	b.Quantity = n(18)
	if _, err := s.Plan(owner, b); err == nil || !strings.Contains(err.Error(), "insufficient") {
		t.Fatalf("expected insufficient funds, got %v", err)
	}
}
