package qledger

import (
	"bytes"
	"reflect"
	"runtime"
	"strconv"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
)

type replayExecutionFixture struct {
	parent State
	seed   map[string][]byte
	txs    [][]byte
	points []utxo.Outpoint
	second utxo.Outpoint
}

// Spend the first grant in a chain and reserve the second for a two-input
// payment. Both grants belong to fixture key 1 and mature at height one.
func newReplayExecution(t *testing.T, count int) replayExecutionFixture {
	t.Helper()
	a := utxo.AmountFromUint64
	m := ledgerManifest(t)[:headerSize+grantSize]
	le.PutUint32(m[headerSize-4:], 2)
	m = append(m, m[headerSize:]...)
	copy(m[headerSize+1:], amountBytes(a(256)))
	copy(m[headerSize+grantSize+1:], amountBytes(a(64)))
	g, err := New(m)
	appMust(t, err)
	f := replayExecutionFixture{parent: *g, seed: g.changes, txs: make([][]byte, count), points: make([]utxo.Outpoint, count+1)}
	f.parent.changes = nil
	f.points[0].TxID = digest("grant", g.network[:], le.AppendUint32(nil, 0))
	f.second.TxID = digest("grant", g.network[:], le.AppendUint32(nil, 1))
	for i := range f.txs {
		coin := Coin{Value: a(uint64(256 - i)), Owner: g.validators[0].Owner, First: 1}
		f.txs[i], f.points[i+1] = signLedger(t, *g, f.points[i], coin, 1)
	}
	return f
}

func (f replayExecutionFixture) reader(t *testing.T) recordReader {
	t.Helper()
	r := qtree.NewReplay()
	_, err := r.Apply(f.seed)
	appMust(t, err)
	return r.Get
}

func (f replayExecutionFixture) compare(t *testing.T, checks *replayChecks, txs [][]byte, wantPeak int, want error) map[string][]byte {
	t.Helper()
	b := ledgerBlock(f.parent, f.parent.at, txs...)
	serial, edits, err := f.parent.executeFrom(f.reader(t), b)
	if err != want {
		t.Fatalf("serial error = %v, want %v", err, want)
	}
	// The output ID lookup follows staging, while the executor still owns
	// the group. Observe the real execution path without a production hook.
	read := f.reader(t)
	peak := 0
	got, changes, err := f.parent.executeBlock(func(k []byte) ([]byte, error) {
		peak = max(peak, len(checks.pending))
		return read(k)
	}, b, checks)
	if err != want || len(checks.pending) != 0 {
		t.Fatalf("execution error = %v, want %v, pending = %d", err, want, len(checks.pending))
	}
	if len(txs) < 32 || runtime.GOMAXPROCS(0) < 2 {
		wantPeak = 0
	}
	if peak != wantPeak {
		t.Fatalf("observed %d pending witnesses at a read, want %d", peak, wantPeak)
	}
	slots := checks.pending[:cap(checks.pending)]
	for i := range slots {
		if slots[i] != (replaySpend{}) {
			t.Fatalf("retained witness in slot %d", i)
		}
	}
	if want != nil {
		if !reflect.DeepEqual(got, State{}) || changes != nil {
			t.Fatal("failed execution exposed provisional results")
		}
		return nil
	}
	if !reflect.DeepEqual(got, serial) || !reflect.DeepEqual(changes, edits) {
		t.Fatal("state or edits differ from serial execution")
	}
	a := utxo.AmountFromUint64
	if got.Height() != 1 || got.Live() != a(uint64(320-len(txs))) || got.Totals().Burned != a(uint64(len(txs))) ||
		!bytes.Equal(changes["H"], got.header()) {
		t.Fatal("incorrect first-height accounting or header")
	}
	return changes
}

func TestReplayExecutionChain(t *testing.T) {
	f := newReplayExecution(t, 128)
	var checks replayChecks
	var first *replaySpend
	for _, n := range []int{0, 1, 31, 32, 33, 127, 128, 1, 32} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			changes := f.compare(t, &checks, f.txs[:n], n, nil)
			for i := range n {
				v, ok := changes[string(coinKey(f.points[i]))]
				if !ok || v != nil || !bytes.Equal(changes[string(idKey(f.points[i+1].TxID))], []byte{1}) {
					t.Fatalf("missing spend or permanent ID at step %d", i)
				}
			}
			if n > 0 {
				last := Coin{Value: utxo.AmountFromUint64(uint64(256 - n)), Owner: f.parent.validators[0].Owner, First: 1}
				if !bytes.Equal(changes[string(coinKey(f.points[n]))], last.encode()) {
					t.Fatal("wrong final output")
				}
			}
			if first == nil && (n < 32 || runtime.GOMAXPROCS(0) < 2) {
				if checks.pending != nil {
					t.Fatal("allocated a workspace for serial execution")
				}
				return
			}
			if cap(checks.pending) != utxo.MaxBlockInputs {
				t.Fatal("wrong workspace capacity")
			}
			slots := checks.pending[:cap(checks.pending)]
			if first != nil && first != &slots[0] {
				t.Fatal("workspace replaced between blocks")
			}
			first = &slots[0]
		})
	}
}

func TestReplayExecutionInputOrder(t *testing.T) {
	f := newReplayExecution(t, 31)
	a := utxo.AmountFromUint64
	owner := f.parent.validators[0].Owner
	_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	left, right, missing := f.points[31], f.second, utxo.Outpoint{}
	var checks replayChecks
	// A duplicate stops before lookup. A missing second input reaches
	// the reader after 32 checks have been queued. A complete pair
	// reaches the output lookup with 33, even if a signature is bad.
	for _, tc := range []struct {
		name          string
		first, second utxo.Outpoint
		bad, peak     int
		want          error
	}{
		{"valid", left, right, -1, 33, nil},
		{"bad first", left, right, 0, 33, utxo.ErrAuthorization},
		{"bad second", left, right, 1, 33, utxo.ErrAuthorization},
		{"bad before duplicate", left, left, 0, 31, utxo.ErrAuthorization},
		{"duplicate before bad", left, left, 1, 31, utxo.ErrInput},
		{"bad before missing", left, missing, 0, 32, utxo.ErrAuthorization},
		{"missing before bad", left, missing, 1, 32, utxo.ErrEncoding},
		{"missing first", missing, right, 0, 31, utxo.ErrEncoding},
		{"valid after failures", left, right, -1, 33, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Sign the exact modified body. Changing the second outpoint
			// after signing would invalidate the first witness as well.
			encoded, err := utxo.EncodeBody(utxo.Body{
				NetworkID: f.parent.network, Inputs: []utxo.Outpoint{tc.first, tc.second},
				Outputs: []utxo.Output{{Amount: a(288), ConditionType: utxo.ConditionMLDSA65, OwnerID: owner}},
			})
			appMust(t, err)
			body := append([]byte(magic), encoded...)
			raw := bytes.Clone(body)
			for i, amount := range []uint64{225, 64} {
				var w utxo.Witness
				sk.Public().(*mldsa65.PublicKey).Pack(&w.PublicKey)
				d := spendDigest(body, uint32(i), Coin{Value: a(amount), Owner: owner, First: 1})
				appMust(t, mldsa65.SignTo(sk, d[:], []byte(spendContext), false, w.Signature[:]))
				if tc.bad == i {
					w.Signature[0] ^= 1
				}
				raw = append(raw, w.PublicKey[:]...)
				raw = append(raw, w.Signature[:]...)
			}
			f.compare(t, &checks, append(f.txs, raw), tc.peak, tc.want)
		})
	}
}
