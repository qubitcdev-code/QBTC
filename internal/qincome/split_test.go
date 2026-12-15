package qincome

import (
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
)

func TestSplit(t *testing.T) {
	for _, tc := range []struct{ total, share string }{
		{"0", "0"}, {"1", "0"}, {"7", "0"}, {"8", "1"}, {"15", "1"}, {"16", "2"},
		{"21000000000000000000000000", "2625000000000000000000000"},
		{utxo.MaxAmount().String(), "11529215046068469758750000000"},
	} {
		fees, err := utxo.ParseAmount(tc.total)
		if err != nil {
			t.Fatal(err)
		}
		for mask := range 16 {
			var eligible [4]bool
			for i := range eligible {
				eligible[i] = mask&(1<<i) != 0
			}
			credits, burn, err := Split(fees, eligible)
			if err != nil {
				t.Fatal(err)
			}
			sum := burn
			for i, credit := range credits {
				want := "0"
				if eligible[i] {
					want = tc.share
				}
				if credit.String() != want {
					t.Fatalf("fees %s mask %04b slot %d: got %s, want %s", fees, mask, i, credit, want)
				}
				sum, err = sum.Add(credit)
				if err != nil {
					t.Fatal(err)
				}
			}
			if sum != fees {
				t.Fatalf("fees %s mask %04b: accounted for %s", fees, mask, sum)
			}
		}
	}
}
