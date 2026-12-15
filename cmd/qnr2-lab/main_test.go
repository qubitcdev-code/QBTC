package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func wire(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func invoke(t *testing.T, home, mode string, v any) any {
	t.Helper()
	result, err := run(home, mode, wire(t, v))
	if err != nil {
		t.Fatalf("%s: %v", mode, err)
	}
	return result
}

func reject(t *testing.T, home, mode string, f frame) {
	t.Helper()
	if _, err := run(home, mode, wire(t, f)); err == nil {
		t.Fatalf("accepted invalid %s request", mode)
	}
}

func assertMissing(t *testing.T, home, name string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(home, name)); !os.IsNotExist(err) {
		t.Fatalf("unexpected %s in home: %v", name, err)
	}
}

func TestSignedHistory(t *testing.T) {
	var homes [4]string
	keys := make([][]byte, 4)
	for i := range homes {
		homes[i] = t.TempDir()
		keys[i] = invoke(t, homes[i], "gen", nil).([]byte)
		if _, err := run(homes[i], "gen", nil); err == nil {
			t.Fatal("replaced signer key")
		}
	}
	observer := t.TempDir()
	f := invoke(t, observer, "init", keys).(frame)
	other := t.TempDir()
	invoke(t, other, "gen", nil)
	reject(t, other, "step", f)
	assertMissing(t, other, "state.db")
	reject(t, observer, "step", f)
	assertMissing(t, observer, "state.db")

	var observed reply
	for h := 1; h <= 8; h++ {
		e := entry{Signatures: make([][]byte, 4)}
		var expected reply
		for i, home := range homes {
			if i == 3 && h >= 3 && h <= 5 {
				if h == 3 {
					reject(t, home, "step", f)
				}
				// Null and empty strings both represent an omitted vote.
				if h != 4 {
					e.Signatures[i] = []byte{}
				}
				continue
			}
			out := invoke(t, home, "step", f).(reply)
			if len(out.Signature) != mldsa65.SignatureSize || out.Report["height"] != int64(h) {
				t.Fatal("unexpected signed reply", h, i)
			}
			if i == 3 && (h == 6 || h == 8) {
				// Simulate a lost reply after durable catch-up or the final commit.
				retry := invoke(t, home, "step", f).(reply)
				if !reflect.DeepEqual(out, retry) {
					t.Fatal("retry changed the signed reply", h)
				}
				reject(t, home, "observe", f)
				stale := f
				stale.History = stale.History[:h-2]
				reject(t, home, "step", stale)
			}
			e.Signatures[i] = out.Signature
			out.Signature = nil
			if i == 0 {
				expected = out
				e.Root = out.Root
			} else if !reflect.DeepEqual(out, expected) {
				t.Fatal("validator disagreement", h, i)
			}
		}
		f.History = append(f.History, e)
		observed = invoke(t, observer, "observe", f).(reply)
		if !reflect.DeepEqual(observed, expected) {
			t.Fatal("observer disagreement", h)
		}
	}
	assertMissing(t, observer, "seed")
	reject(t, homes[0], "step", f)
	offline := t.TempDir()
	if got := invoke(t, offline, "verify", f); !reflect.DeepEqual(got, observed) {
		t.Fatal("offline verification mismatch")
	}
	assertMissing(t, offline, "state.db")
	assertMissing(t, offline, "seed")
	for _, home := range homes {
		if got := invoke(t, home, "observe", f); !reflect.DeepEqual(got, observed) {
			t.Fatal("reopen mismatch")
		}
	}

	original := wire(t, f)
	for name, mutate := range map[string]func(*frame){
		"wrong manifest":         func(x *frame) { x.Manifest[4] ^= 1 },
		"wrong generator order":  func(x *frame) { x.Keys[0], x.Keys[1] = x.Keys[1], x.Keys[0] },
		"truncated":              func(x *frame) { x.History = x.History[:7] },
		"tampered root":          func(x *frame) { x.History[0].Root = strings.Repeat("0", 64) },
		"short signature list":   func(x *frame) { x.History[0].Signatures = x.History[0].Signatures[:3] },
		"changed signature":      func(x *frame) { x.History[0].Signatures[0][0] ^= 1 },
		"missing vote":           func(x *frame) { x.History[0].Signatures[1] = []byte{} },
		"extra vote":             func(x *frame) { x.History[2].Signatures[3] = x.History[0].Signatures[3] },
		"swapped votes":          func(x *frame) { v := x.History[0].Signatures; v[0], v[1] = v[1], v[0] },
		"vote from wrong height": func(x *frame) { x.History[1].Signatures[0] = x.History[0].Signatures[0] },
	} {
		t.Run(name, func(t *testing.T) {
			var bad frame
			if err := json.Unmarshal(original, &bad); err != nil {
				t.Fatal(err)
			}
			mutate(&bad)
			reject(t, offline, "verify", bad)
			if len(bad.History) == 8 {
				fresh := t.TempDir()
				reject(t, fresh, "observe", bad)
				assertMissing(t, fresh, "state.db")
			}
		})
	}
}

func TestRetryRejectsConflictingDurableBlock(t *testing.T) {
	home := t.TempDir()
	keys := scheduleKeys()
	keys[0] = invoke(t, home, "gen", nil).([]byte)
	f := invoke(t, home, "init", keys).(frame)
	path := filepath.Join(home, "state.db")
	db, err := qledger.Open(path, f.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	b, err := block(keys, db)
	if err != nil {
		t.Fatal(err)
	}
	b.Hash[0] ^= 1
	want, err := db.Apply(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reject(t, home, "step", f)
	reopened, err := qledger.Open(path, f.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, got := reopened.Tip(); got != want {
		t.Fatal("replaced divergent checkpoint")
	}
}
