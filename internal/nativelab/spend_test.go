package nativelab

import (
	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"testing"
)

func TestAuthenticatedSpending(t *testing.T) {
	v, _ := fixture(t)
	a, _ := auditHistory(t)
	r, err := Replay(t.Context(), a, decode(t, v.Manifest), 3)
	must(t, err)
	r.Transactions = []string{"01"}
	if r.Includes(0, []byte{1}) || r.Includes(^uint32(0), nil) {
		t.Fatal("unverified receipt")
	}
	for _, candidate := range []*Report{nil, {}, r} {
		for _, seed := range []*[mldsa65.SeedSize]byte{nil, {1, 2, 3}} {
			if wire, value, err := candidate.SpendOne(seed, utxo.Hash{1}); err == nil || wire != nil || !value.IsZero() {
				t.Fatal("unfunded spend")
			}
		}
	}
}
