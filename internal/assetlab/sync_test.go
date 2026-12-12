//go:build boltfault

package assetlab

import (
	"errors"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
	gofail "go.etcd.io/gofail/runtime"
)

func TestStoreSyncFailure(t *testing.T) {
	for _, point := range []string{"beforeSyncDataPages", "beforeSyncMetaPage"} {
		t.Run(point, func(t *testing.T) {
			path, network, allocations, block := storeFixture(t)
			s := openStoreFixture(t, path, network, allocations)
			if _, err := s.InitChain(network, allocations); err != nil {
				t.Fatal(err)
			}
			result, err := s.Finalize(block)
			if err != nil {
				t.Fatal(err)
			}
			if err := gofail.Enable(point, `return("injected lab sync failure")`); err != nil {
				t.Fatal(err)
			}
			err = s.Commit()
			if disableErr := gofail.Disable(point); disableErr != nil {
				t.Fatal(disableErr)
			}
			requireFailure := func(err error) {
				t.Helper()
				if !errors.Is(err, utxo.ErrCommitUncertain) {
					t.Fatalf("expected uncertain commit, got %v", err)
				}
			}
			requireFailure(err)
			_, err = s.Info()
			requireFailure(err)
			_, err = s.Snapshot()
			requireFailure(err)
			_, err = s.InitChain(network, allocations)
			requireFailure(err)
			_, err = s.Finalize(block)
			requireFailure(err)
			requireFailure(s.Commit())
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			recovered := openStoreFixture(t, path, network, allocations)
			defer recovered.Close()
			info, err := recovered.Info()
			if err != nil || info.Height > 1 || point == "beforeSyncDataPages" && info.Height != 0 {
				t.Fatalf("unexpected durable height %+v: %v", info, err)
			}
			if replay, err := recovered.Finalize(block); err != nil || replay != result {
				t.Fatalf("unexpected replay %+v: %v", replay, err)
			}
			if err := recovered.Commit(); err != nil {
				t.Fatal(err)
			}
			expected, err := New(network, allocations)
			if err != nil {
				t.Fatal(err)
			}
			if err := expected.ApplyBlock(1, block.Transactions); err != nil {
				t.Fatal(err)
			}
			requireStored(t, recovered, expected, block)
		})
	}
}
