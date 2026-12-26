package utxo

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

func bufferWire(t testing.TB, inputs, outputs int, mark byte) []byte {
	t.Helper()
	var tx Transaction
	tx.NetworkID[0] = mark
	for i := range inputs {
		tx.Inputs = append(tx.Inputs, Outpoint{TxID: Hash{mark, byte(i)}, Index: uint32(i)})
		w := Witness{}
		w.PublicKey[len(w.PublicKey)-1] = mark
		w.Signature[0], w.Signature[len(w.Signature)-1] = byte(i), mark
		tx.Witnesses = append(tx.Witnesses, w)
	}
	for i := range outputs {
		tx.Outputs = append(tx.Outputs, Output{
			Amount: MaxAmount(), ConditionType: ConditionMLDSA65, OwnerID: Hash{byte(i), mark},
		})
	}
	wire, err := EncodeTransaction(tx)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func TestAtomicBytesLEUncheckedWire(t *testing.T) {
	raw := bufferWire(t, 1, 1, 1)
	const offset = 38 + inputSize
	units := bytes.Repeat([]byte{0xff}, amountSize)
	copy(raw[offset:], units)
	var buffer TransactionBuffer
	tx, err := buffer.Decode(raw)
	if err != nil {
		t.Fatalf("structural decode failed before validation: %v", err)
	}
	got := tx.Outputs[0].Amount.AtomicBytesLE()
	if !bytes.Equal(got[:], units) {
		t.Fatal("structural decode changed the amount")
	}
	if a, err := AmountFromAtomicBytesLE(got); !errors.Is(err, ErrAmount) || !a.IsZero() {
		t.Fatalf("checked decode returned %v, %v", a, err)
	}
}

func TestTransactionBuffer(t *testing.T) {
	var b TransactionBuffer
	original := bufferWire(t, 1, 1, 1)
	independent, err := DecodeTransaction(original)
	if err != nil {
		t.Fatal(err)
	}
	for i, size := range [][2]int{{1, 1}, {1, MaxOutputs}, {MaxInputs, 1}, {2, 2}, {MaxInputs, MaxOutputs}, {1, 1}} {
		raw := bufferWire(t, size[0], size[1], byte(i+2))
		ref, err := DecodeTransaction(raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := b.Decode(raw)
		if err != nil || !reflect.DeepEqual(got, ref) {
			t.Fatalf("decode %v: %v", size, err)
		}
		if (&got.Inputs[0] == &b.input[0]) != (size[0] == 1) ||
			(&got.Witnesses[0] == &b.witness[0]) != (size[0] == 1) ||
			(&got.Outputs[0] == &b.output[0]) != (size[1] == 1) {
			t.Fatalf("unexpected storage for %v", size)
		}
		clear(raw)
		if !reflect.DeepEqual(got, ref) {
			t.Fatal("the result retained caller bytes")
		}
	}
	clear(b.witness[0].Signature[:])
	if encoded, err := EncodeTransaction(independent); err != nil || !bytes.Equal(encoded, original) {
		t.Fatal("ordinary decode shared storage", err)
	}
}

func TestTransactionBufferRejectsMalformed(t *testing.T) {
	var b TransactionBuffer
	for _, raw := range [][]byte{bufferWire(t, 1, 1, 7), bufferWire(t, MaxInputs, MaxOutputs, 8)} {
		mutate := func(i int) []byte {
			data := bytes.Clone(raw)
			data[i] ^= 0xff
			return data
		}
		inputs := int(raw[34])
		outputCount := 36 + inputs*inputSize
		lastCondition := len(raw) - inputs*witnessSize - outputSize + amountSize
		for _, bad := range [][]byte{
			nil, raw[:35], raw[:outputCount+1], raw[:lastCondition], raw[:len(raw)-1],
			append(bytes.Clone(raw), 0), make([]byte, MaxTransactionBytes+1),
			mutate(0), mutate(34), mutate(outputCount), mutate(lastCondition),
		} {
			_, want := DecodeTransaction(bad)
			got, err := b.Decode(bad)
			if !errors.Is(want, ErrEncoding) || !errors.Is(err, ErrEncoding) ||
				err.Error() != want.Error() || !reflect.DeepEqual(got, Transaction{}) {
				t.Fatalf("different validation result for %d bytes: %v, %v", len(bad), err, want)
			}
			decoded, err := b.Decode(raw)
			if err != nil {
				t.Fatal(err)
			}
			if encoded, err := EncodeTransaction(decoded); err != nil || !bytes.Equal(encoded, raw) {
				t.Fatal("buffer reuse after malformed transaction", err)
			}
		}
	}
}

func BenchmarkTransactionBuffer(b *testing.B) {
	raw := bufferWire(b, 1, 1, 9)
	b.Run("independent", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := DecodeTransaction(raw); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("private", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var buf TransactionBuffer
			if _, err := buf.Decode(raw); err != nil {
				b.Fatal(err)
			}
		}
	})
}
