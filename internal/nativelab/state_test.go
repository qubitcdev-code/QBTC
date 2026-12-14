package nativelab

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
)

type transaction struct{ Raw, ID string }
type vectors struct {
	Manifest, Network string
	Transfer          transaction
	Reward            transaction `json:"reward_spend"`
	Wrong             transaction `json:"wrong_domain"`
	States            []struct {
		Height         int64
		Block          string
		Seconds, Nanos int64
		App            string `json:"app_hash"`
		Burned         string
	}
}

func decode(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func fixture(t *testing.T) (vectors, *State) {
	t.Helper()
	b, err := os.ReadFile("../../docs/protocol/testdata/native-v1/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	s, err := New(decode(t, v.Manifest))
	if err != nil || s.NetworkID() != utxo.Hash(decode(t, v.Network)) || len(v.States) != 4 {
		t.Fatal("genesis", err)
	}
	return v, s
}
func block(t *testing.T, v vectors, s *State, h int) Block {
	a := v.States[h]
	b := Block{Height: a.Height, Hash: utxo.Hash(decode(t, a.Block)), Time: time.Unix(a.Seconds, a.Nanos)}
	if h > 1 {
		for i, val := range s.validators {
			flag := types.BlockIDFlagCommit
			if h == 2 && i == 3 {
				flag = types.BlockIDFlagAbsent
			}
			b.Votes = append(b.Votes, issuance.Vote{Address: val.Address, Power: val.Power, Flag: flag})
		}
	}
	if h == 1 {
		b.Transactions = [][]byte{decode(t, v.Transfer.Raw)}
	}
	if h == 3 {
		b.Transactions = [][]byte{decode(t, v.Reward.Raw)}
	}
	return b
}

func reject(t *testing.T, s *State, b Block, want error) {
	t.Helper()
	before := s.AppHash()
	result, err := s.Apply(b)
	if err == nil || (want != nil && !errors.Is(err, want)) || result != s || s.AppHash() != before {
		t.Fatalf("expected rejection %v without mutation, got %v", want, err)
	}
}

func TestPublishedHistory(t *testing.T) {
	v, s := fixture(t)
	for h, a := range v.States {
		if h > 0 {
			b := block(t, v, s, h)
			if h == 2 {
				early := b
				early.Transactions = [][]byte{decode(t, v.Reward.Raw)}
				reject(t, s, early, utxo.ErrInput)
			}
			old := s.AppHash()
			next, err := s.Apply(b)
			if err != nil || s.AppHash() != old {
				t.Fatal(h, err)
			}
			s = next
			reject(t, s, b, errInvalid)
		}
		if s.AppHash() != utxo.Hash(decode(t, a.App)) || s.Height() != int64(h) || s.Totals().Burned.String() != a.Burned {
			t.Fatalf("height %d got %x", h, s.AppHash())
		}
	}
	if _, ok := s.Lookup(utxo.Outpoint{TxID: utxo.Hash(decode(t, v.Reward.ID))}); !ok {
		t.Fatal("missing payment")
	}
}

func TestRejection(t *testing.T) {
	v, s := fixture(t)
	b := block(t, v, s, 1)
	original := b.Transactions[0]
	bad := bytes.Clone(original)
	bad[len(bad)-1] ^= 1
	foreign := bytes.Clone(original)
	foreign[6] ^= 1
	cases := []struct {
		raw  [][]byte
		want error
	}{
		{[][]byte{original[4:]}, utxo.ErrEncoding},
		{[][]byte{original[:5]}, utxo.ErrEncoding},
		{[][]byte{foreign}, utxo.ErrNetwork},
		{[][]byte{decode(t, v.Wrong.Raw)}, utxo.ErrAuthorization},
		{[][]byte{bad}, utxo.ErrAuthorization},
		{[][]byte{original, original}, utxo.ErrOutpoint},
		{[][]byte{make([]byte, utxo.MaxTransactionBytes+1)}, utxo.ErrEncoding},
		{[][]byte{make([]byte, utxo.MaxBlockTxBytes+1)}, utxo.ErrBlockLimit},
	}
	for _, tc := range cases {
		b.Transactions = tc.raw
		reject(t, s, b, tc.want)
	}
	b.Transactions = [][]byte{original}
	b.Time = b.Time.Add(time.Second)
	reject(t, s, b, nil)
}

func TestRejectManifest(t *testing.T) {
	v, _ := fixture(t)
	raw := decode(t, v.Manifest)
	for _, n := range []int{0, headerSize - 1, len(raw) - 1} {
		if _, err := New(raw[:n]); err == nil {
			t.Fatal(n)
		}
	}
	for i, mutate := range []func([]byte){
		func(b []byte) { b[0] ^= 1 },
		func(b []byte) { le.PutUint64(b[36:], math.MaxUint64-62135596799) },
		func(b []byte) { le.PutUint64(b[44+validatorSize-40:], 0) },
		func(b []byte) { copy(b[44:], b[44+validatorSize:44+2*validatorSize]) },
		func(b []byte) { le.PutUint32(b[headerSize-4:], maxGrants+1) },
		func(b []byte) { b[headerSize] = byte(issuance.Reserve) },
		func(b []byte) { clear(b[headerSize+1 : headerSize+17]) },
		func(b []byte) { clear(b[headerSize+49 : headerSize+57]) },
		func(b []byte) { b[headerSize+16] = 255 },
	} {
		bad := bytes.Clone(raw)
		mutate(bad)
		if _, err := New(bad); err == nil {
			t.Fatal(i)
		}
	}
}

func signed(t *testing.T, s *State, inputs []utxo.Outpoint, values []uint64, first byte, swap bool) []byte {
	t.Helper()
	pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{first})
	var key [mldsa65.PublicKeySize]byte
	pk.Pack(&key)
	tx := utxo.Transaction{Body: utxo.Body{NetworkID: s.network, Inputs: inputs}}
	for _, v := range values {
		tx.Outputs = append(tx.Outputs, utxo.Output{ConditionType: 1, Amount: utxo.AmountFromUint64(v), OwnerID: utxo.OwnerID(key)})
	}
	body, err := utxo.EncodeBody(tx.Body)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range inputs {
		index := i
		if swap {
			index = 1 - i
		}
		d := spendDigest(append([]byte(magic), body...), uint32(index), s.coins[p])
		w := utxo.Witness{PublicKey: key}
		if err := mldsa65.SignTo(sk, d[:], []byte("QBTC/QNR1"), false, w.Signature[:]); err != nil {
			t.Fatal(err)
		}
		tx.Witnesses = append(tx.Witnesses, w)
	}
	raw, err := utxo.EncodeTransaction(tx)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte(magic), raw...)
}

func TestInputPositionsAndSameBlock(t *testing.T) {
	v, s := fixture(t)
	a := utxo.Outpoint{TxID: digest("grant", s.network[:], le.AppendUint32(nil, 0))}
	locked := utxo.Outpoint{TxID: digest("grant", s.network[:], le.AppendUint32(nil, 1))}
	b := block(t, v, s, 1)
	for _, values := range [][]uint64{{0}, {100}, {101}} {
		b.Transactions = [][]byte{signed(t, s, []utxo.Outpoint{a}, values, 1, false)}
		reject(t, s, b, utxo.ErrAmount)
	}
	b.Transactions = [][]byte{signed(t, s, []utxo.Outpoint{locked}, []uint64{1}, 2, false)}
	reject(t, s, b, utxo.ErrInput)
	b.Transactions = [][]byte{signed(t, s, []utxo.Outpoint{a, a}, []uint64{1}, 1, false)}
	reject(t, s, b, utxo.ErrInput)
	split := signed(t, s, []utxo.Outpoint{a}, []uint64{40, 40}, 1, false)
	b.Transactions = [][]byte{split}
	tmp, err := s.Apply(b)
	if err != nil {
		t.Fatal(err)
	}
	id := digest("tx", split[:len(split)-mldsa65.PublicKeySize-mldsa65.SignatureSize])
	points := []utxo.Outpoint{{TxID: id}, {TxID: id, Index: 1}}
	b.Transactions = [][]byte{split, signed(t, tmp, points, []uint64{79}, 1, true)}
	reject(t, s, b, utxo.ErrAuthorization)
	b.Transactions[1] = signed(t, tmp, points, []uint64{79}, 1, false)
	got, err := s.Apply(b)
	if err != nil || got.Totals().Burned.String() != "21" {
		t.Fatal(err)
	}
	if _, ok := got.created[id]; !ok {
		t.Fatal("lost spent ID")
	}
}

func TestWideGrantAndLifetimeLimit(t *testing.T) {
	v, _ := fixture(t)
	raw := decode(t, v.Manifest)
	limit, err := utxo.ParseQBTC("9500000")
	if err != nil {
		t.Fatal(err)
	}
	copy(raw[headerSize+1:], amountBytes(limit))
	s, err := New(raw)
	if err != nil || s.Totals().Issued[issuance.Mining] != limit {
		t.Fatal(err)
	}
	p := utxo.Outpoint{TxID: digest("grant", s.network[:], le.AppendUint32(nil, 0))}
	c, ok := s.Lookup(p)
	if !ok || c.Value != limit {
		t.Fatal("wide value truncated")
	}
	b := block(t, v, s, 1)
	b.Transactions = [][]byte{signed(t, s, []utxo.Outpoint{p}, []uint64{1}, 1, false)}
	next, err := s.Apply(b)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := limit.Sub(utxo.AmountFromUint64(1))
	if next.Totals().Burned != want || next.Totals().Issued[issuance.Mining] != limit {
		t.Fatal("wide fee mismatch")
	}
	excess, _ := limit.Add(utxo.AmountFromUint64(1))
	copy(raw[headerSize+1:], amountBytes(excess))
	if _, err := New(raw); err == nil {
		t.Fatal("one atom over budget")
	}
}

func TestBlockInputLimit(t *testing.T) {
	v, _ := fixture(t)
	base := decode(t, v.Manifest)
	raw := bytes.Clone(base[:headerSize])
	le.PutUint32(raw[headerSize-4:], 129)
	for range 129 {
		raw = append(raw, base[headerSize:headerSize+grantSize]...)
	}
	s, err := New(raw)
	if err != nil {
		t.Fatal(err)
	}
	b := block(t, v, s, 1)
	b.Transactions = nil
	for i := 0; i < 128; i += 16 {
		var inputs []utxo.Outpoint
		for j := range 16 {
			inputs = append(inputs, utxo.Outpoint{TxID: digest("grant", s.network[:], le.AppendUint32(nil, uint32(i+j)))})
		}
		b.Transactions = append(b.Transactions, signed(t, s, inputs, []uint64{1599}, 1, false))
	}
	if ok, err := s.Apply(b); err != nil || ok.Totals().Burned.String() != "8" {
		t.Fatal("128 inputs", err)
	}
	last := utxo.Outpoint{TxID: digest("grant", s.network[:], le.AppendUint32(nil, 128))}
	b.Transactions = append(b.Transactions, signed(t, s, []utxo.Outpoint{last}, []uint64{99}, 1, false))
	reject(t, s, b, utxo.ErrBlockLimit)
}
