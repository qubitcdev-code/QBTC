package assetlab

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
)

func wireFixture(k int) (Body, *mldsa65.PrivateKey) {
	pub, key := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{9})
	var packed [mldsa65.PublicKeySize]byte
	pub.Pack(&packed)
	b := Body{Network: utxo.Hash{1}, Op: Issue, Recipient: utxo.OwnerID(packed),
		Quantity: utxo.MaxAmount(), Fee: utxo.AmountFromUint64(1),
		Native: utxo.Outpoint{TxID: utxo.Hash{2}, Index: 0x01020304}}
	if k > 0 {
		b.Op = Transfer
		b.Asset = utxo.Hash{3}
		for i := range k {
			b.Tokens = append(b.Tokens, utxo.Outpoint{TxID: utxo.Hash{4}, Index: uint32(k - i)})
		}
	}
	return b, key
}

func TestWireRoundTrip(t *testing.T) {
	for _, k := range []int{0, 1, 16} {
		b, key := wireFixture(k)
		raw, err := Sign(b, key)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) != 5447+36*k || !bytes.Equal(raw[181:185], []byte{4, 3, 2, 1}) {
			t.Fatalf("unexpected wire layout for %d token inputs", k)
		}
		tx, err := Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		body := raw[:186+36*k]
		var issued utxo.Hash
		if k == 0 {
			issued = hash("asset", body)
		}
		if !reflect.DeepEqual(tx.Body, b) || tx.ID != hash("tx", body) || tx.IssuedID != issued || tx.Owner != b.Recipient {
			t.Fatalf("wrong transaction with %d token inputs: %+v", k, tx)
		}
		again, err := Sign(tx.Body, key)
		if err != nil || !bytes.Equal(again, raw) {
			t.Fatalf("deterministic signing failed: %v", err)
		}
		if _, err := utxo.DecodeTransaction(raw); err == nil {
			t.Fatal("ordinary v2 decoder accepted QAL1")
		}
	}
}

func TestWireRejectsV2(t *testing.T) {
	data, err := os.ReadFile("../../testdata/transfer-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Transaction string `json:"transaction"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(fixture.Transaction)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := utxo.DecodeTransaction(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(raw); !errors.Is(err, utxo.ErrEncoding) {
		t.Fatalf("ordinary v2 transaction: %v", err)
	}
}

func TestWireRejectsMalformedBodies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		count  int
		change func([]byte)
		want   error
	}{
		{"magic", 0, func(b []byte) { b[0] = 0 }, utxo.ErrEncoding},
		{"operation", 1, func(b []byte) { b[36] = 3 }, utxo.ErrEncoding},
		{"issue names an asset", 0, func(b []byte) { b[37] = 1 }, utxo.ErrEncoding},
		{"issue for another owner", 0, func(b []byte) { b[69] ^= 1 }, utxo.ErrAuthorization},
		{"issue spends tokens", 1, func(b []byte) { b[36] = Issue; clear(b[37:69]) }, utxo.ErrEncoding},
		{"transfer without tokens", 0, func(b []byte) { b[36] = Transfer; b[37] = 1 }, utxo.ErrEncoding},
		{"transfer of native asset", 1, func(b []byte) { clear(b[37:69]) }, utxo.ErrEncoding},
		{"zero quantity", 0, func(b []byte) { clear(b[101:117]) }, utxo.ErrAmount},
		{"zero fee", 0, func(b []byte) { clear(b[117:133]) }, utxo.ErrAmount},
		{"quantity above bound", 1, func(b []byte) { b[101]++ }, utxo.ErrAmount},
		{"fee above bound", 1, func(b []byte) { b[132] = 1 }, utxo.ErrAmount},
		{"change above bound", 1, func(b []byte) { b[148] = 1 }, utxo.ErrAmount},
		{"native reused as token", 1, func(b []byte) { copy(b[186:222], b[149:185]) }, utxo.ErrInput},
		{"duplicate token", 2, func(b []byte) { copy(b[222:258], b[186:222]) }, utxo.ErrInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, key := wireFixture(tc.count)
			raw, err := Sign(b, key)
			if err != nil {
				t.Fatal(err)
			}
			// Give each malformed body a valid signature to isolate its structural rejection.
			body := raw[:186+36*tc.count]
			tc.change(body)
			digest := hash("sign", body)
			if err := mldsa65.SignTo(key, digest[:], []byte("QBTC/LAB/1"), false, raw[len(raw)-mldsa65.SignatureSize:]); err != nil {
				t.Fatal(err)
			}
			if _, err := Decode(raw); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestWireLengthAndAuthorization(t *testing.T) {
	b, key := wireFixture(16)
	raw, err := Sign(b, key)
	if err != nil {
		t.Fatal(err)
	}
	const size = 186 + 36*16
	oversized := append(bytes.Clone(raw[:size]), make([]byte, 36)...)
	oversized = append(oversized, raw[size:]...)
	oversized[185] = 17
	mismatch := bytes.Clone(raw)
	mismatch[185] = 15
	for _, bad := range [][]byte{nil, raw[:185], raw[:len(raw)-1], append(bytes.Clone(raw), 0), mismatch, oversized} {
		if _, err := Decode(bad); !errors.Is(err, utxo.ErrEncoding) {
			t.Fatalf("bad length %d: %v", len(bad), err)
		}
	}
	tooMany, _ := wireFixture(17)
	if _, err := Sign(tooMany, key); !errors.Is(err, utxo.ErrEncoding) {
		t.Fatalf("signed 17 token inputs: %v", err)
	}
	for _, offset := range []int{4, 37, 69, 101, 117, 133, 149, 186, size - 1, size, size + mldsa65.PublicKeySize, len(raw) - 1} {
		changed := bytes.Clone(raw)
		changed[offset] ^= 2
		if _, err := Decode(changed); err == nil {
			t.Fatalf("accepted mutation at %d", offset)
		}
	}
	reordered := bytes.Clone(raw)
	copy(reordered[186:222], raw[222:258])
	copy(reordered[222:258], raw[186:222])
	if _, err := Decode(reordered); !errors.Is(err, utxo.ErrAuthorization) {
		t.Fatalf("reordered inputs: %v", err)
	}
	digest := hash("sign", raw[:size])
	if err := mldsa65.SignTo(key, digest[:], []byte(utxo.SpendContext), false, raw[size+mldsa65.PublicKeySize:]); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(raw); !errors.Is(err, utxo.ErrAuthorization) {
		t.Fatalf("wrong signature context: %v", err)
	}
}
