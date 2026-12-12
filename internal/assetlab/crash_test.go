//go:build unix

package assetlab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
)

// Use the first two QIP 144 payments so the expected durable hashes come from
// the reviewed vectors, independently of the store's execution path.
func TestAssetStoreCrashRecovery(t *testing.T) {
	n := utxo.AmountFromUint64
	a, key := labIdentity(1)
	b, _ := labIdentity(2)
	network := utxo.Hash(bytes.Repeat([]byte{0x44}, 32))
	allocations := []utxo.Output{
		{OwnerID: a, Amount: n(100), ConditionType: utxo.ConditionMLDSA65},
		{OwnerID: b, Amount: n(100), ConditionType: utxo.ConditionMLDSA65},
	}
	genesis := hash("genesis", network[:])
	issue, issued := signedOperation(t, Body{
		Network: network, Op: Issue, Recipient: a, Quantity: n(1000), Fee: n(10), Change: n(90),
		Native: utxo.Outpoint{TxID: genesis},
	}, key)
	move, moved := signedOperation(t, Body{
		Network: network, Op: Transfer, Asset: issued.IssuedID, Recipient: b, Quantity: n(250), Fee: n(2), Change: n(88),
		Native: utxo.Outpoint{TxID: issued.ID}, Tokens: []utxo.Outpoint{{TxID: issued.ID, Index: 1}},
	}, key)
	blocks := []utxo.Block{
		{Height: 1, Hash: utxo.Hash{1}, Transactions: [][]byte{issue}},
		{Height: 2, Hash: utxo.Hash{2}, Transactions: [][]byte{move}},
	}
	hashes := []string{
		"129be1d32d22891081605fd8fce5e0d41077f470a8eb6d39db6f103bf43cb0f1",
		"b2b3d4dd68e3e35f51b4ca26a34fe27970d1e462c7cfadcf7263dc021eb4d895",
		"997a1252b91a91e2878aec50c43813f79f63e3eb8a2e7a5e5295267e7885811b",
	}
	finalize := func(t *testing.T, store *Store, block utxo.Block) utxo.BlockResult {
		t.Helper()
		got, err := store.Finalize(block)
		if err != nil || got.TransactionCount != 1 || fmt.Sprintf("%x", got.AppHash) != hashes[block.Height] {
			t.Fatalf("finalize height %d: %+v, error %v", block.Height, got, err)
		}
		return got
	}
	commit := func(t *testing.T, store *Store) {
		t.Helper()
		if err := store.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	const childPath = "QBTC_ASSET_CRASH_DATABASE"
	const childPhase = "QBTC_ASSET_CRASH_PHASE"
	if path := os.Getenv(childPath); path != "" {
		// Do not defer Close. The process must die with the database open.
		store, err := Open(path, network, allocations)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := store.InitChain(network, allocations); err != nil || fmt.Sprintf("%x", got) != hashes[0] {
			t.Fatalf("initialize: %x, error %v", got, err)
		}
		stop := func(phase string) {
			if os.Getenv(childPhase) != phase {
				return
			}
			fmt.Println("reached", phase)
			if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			select {}
		}
		for _, block := range blocks {
			finalize(t, store, block)
			stop(fmt.Sprintf("finalize-%d", block.Height))
			commit(t, store)
			stop(fmt.Sprintf("commit-%d", block.Height))
		}
		t.Fatal("unknown crash phase")
	}

	check := func(t *testing.T, store *Store, height uint64) {
		t.Helper()
		info, err := store.Info()
		if err != nil || !info.Initialized || info.Height != height || fmt.Sprintf("%x", info.AppHash) != hashes[height] {
			t.Fatalf("expected durable height %d, got %+v, error %v", height, info, err)
		}
		if height > 0 {
			block := blocks[height-1]
			batch, err := batchHash(block.Transactions)
			if err != nil || info.LastBlockHash != block.Hash || info.TransactionCount != 1 || info.BatchHash != batch {
				t.Fatalf("incorrect replay metadata at height %d: %+v, error %v", height, info, err)
			}
		}
		s, err := store.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		assets := map[utxo.Hash]utxo.Amount{}
		outputs := map[utxo.Outpoint]Output{
			{TxID: genesis, Index: 1}: {Owner: b, Amount: n(100)},
		}
		if height > 0 {
			assets[issued.IssuedID] = n(1000)
		}
		switch height {
		case 0:
			outputs[utxo.Outpoint{TxID: genesis}] = Output{Owner: a, Amount: n(100)}
		case 1:
			outputs[utxo.Outpoint{TxID: issued.ID}] = Output{Owner: a, Amount: n(90)}
			outputs[utxo.Outpoint{TxID: issued.ID, Index: 1}] = Output{Owner: a, Asset: issued.IssuedID, Amount: n(1000)}
		case 2:
			outputs[utxo.Outpoint{TxID: moved.ID}] = Output{Owner: a, Amount: n(88)}
			outputs[utxo.Outpoint{TxID: moved.ID, Index: 1}] = Output{Owner: b, Asset: issued.IssuedID, Amount: n(250)}
			outputs[utxo.Outpoint{TxID: moved.ID, Index: 2}] = Output{Owner: a, Asset: issued.IssuedID, Amount: n(750)}
		}
		if s.Height != height || s.Network != network || s.GenesisSupply != n(200) || s.AppHash() != info.AppHash ||
			s.Burned != n([]uint64{0, 10, 12}[height]) || !maps.Equal(s.Assets, assets) || !maps.Equal(s.Outputs, outputs) {
			t.Fatalf("incorrect recovered state at height %d: %+v", height, s)
		}
	}

	recoverBlock := func(t *testing.T, path string, durable uint64, block utxo.Block) utxo.BlockResult {
		t.Helper()
		store, err := Open(path, network, allocations)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := store.Close(); err != nil {
				t.Error(err)
			}
		}()
		check(t, store, durable)
		got := finalize(t, store, block)
		check(t, store, durable)
		commit(t, store)
		check(t, store, block.Height)
		return got
	}

	for _, block := range blocks {
		for _, stage := range []string{"finalize", "commit"} {
			phase := fmt.Sprintf("%s-%d", stage, block.Height)
			t.Run(phase, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "experiment.db")
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAssetStoreCrashRecovery$")
				cmd.Env = append(os.Environ(), childPath+"="+path, childPhase+"="+phase)
				raw, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if ctx.Err() != nil || !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL ||
					!bytes.Contains(raw, []byte("reached "+phase+"\n")) {
					t.Fatalf("expected SIGKILL at %s, got %v (context %v): %s", phase, err, ctx.Err(), raw)
				}

				durable := block.Height
				if stage == "finalize" {
					durable--
				}
				// Reopen once to recover and once more to prove the exact
				// replay is idempotent even after losing all in-memory state.
				first := recoverBlock(t, path, durable, block)
				if got := recoverBlock(t, path, block.Height, block); got != first {
					t.Fatalf("replay changed result: %+v, want %+v", got, first)
				}
			})
		}
	}
}
