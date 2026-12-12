//go:build boltfault && unix

package assetlab

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	gofail "go.etcd.io/gofail/runtime"
)

func TestAssetWritePhaseRecovery(t *testing.T) {
	_, network, allocations, block := storeFixture(t)
	if path := os.Getenv("QBTC_ASSET_WRITE_DATABASE"); path != "" {
		store := openStoreFixture(t, path, network, allocations)
		genesis := os.Getenv("QBTC_ASSET_WRITE_OPERATION") == "InitChain"
		if !genesis {
			if _, err := store.InitChain(network, allocations); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Finalize(block); err != nil {
				t.Fatal(err)
			}
		}
		// Arm only the target write, after creating the database and staging
		// any transactions. The parent waits for the instrumented bbolt hook.
		if err := gofail.Enable(os.Getenv("QBTC_ASSET_WRITE_POINT"), `return("terminate")`); err != nil {
			t.Fatal(err)
		}
		var err error
		if genesis {
			_, err = store.InitChain(network, allocations)
		} else {
			err = store.Commit()
		}
		t.Fatalf("write returned before SIGKILL: %v", err)
	}

	initial, err := New(network, allocations)
	if err != nil {
		t.Fatal(err)
	}
	committed := *initial
	if err := committed.ApplyBlock(block.Height, block.Transactions); err != nil {
		t.Fatal(err)
	}
	want := utxo.BlockResult{AppHash: committed.AppHash(), TransactionCount: uint32(len(block.Transactions))}
	for _, operation := range []string{"InitChain", "Commit"} {
		for _, point := range []string{"beforeSyncDataPages", "beforeSyncMetaPage"} {
			t.Run(operation+"/"+point, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "lab.db")
				killAssetWrite(t, path, operation, point)
				store := openStoreFixture(t, path, network, allocations)
				defer store.Close()
				info, err := store.Info()
				if err != nil {
					t.Fatal(err)
				}
				// Before metadata is written only the old state can be visible.
				// Before its sync the OS may expose either complete checkpoint.
				if operation == "InitChain" {
					if info.Initialized {
						if point == "beforeSyncDataPages" {
							t.Fatal("genesis visible before metadata write")
						}
						requireStored(t, store, initial, utxo.Block{})
					} else {
						if info != (Info{}) {
							t.Fatalf("partial genesis metadata: %+v", info)
						}
						if snapshot, err := store.Snapshot(); snapshot != nil || !errors.Is(err, utxo.ErrUninitialized) {
							t.Fatalf("unexpected uninitialized snapshot: %+v, error %v", snapshot, err)
						}
					}
					if got, err := store.InitChain(network, allocations); err != nil || got != initial.AppHash() {
						t.Fatalf("recover genesis: %x, error %v", got, err)
					}
					requireStored(t, store, initial, utxo.Block{})
				} else if info.Height == block.Height {
					if point == "beforeSyncDataPages" {
						t.Fatal("block visible before metadata write")
					}
					requireStored(t, store, &committed, block)
				} else {
					requireStored(t, store, initial, utxo.Block{})
				}

				for range 2 {
					if got, err := store.Finalize(block); err != nil || got != want {
						t.Fatalf("recover block: %+v, want %+v, error %v", got, want, err)
					}
					if err := store.Commit(); err != nil {
						t.Fatal(err)
					}
					requireStored(t, store, &committed, block)
				}
			})
		}
	}
}

func killAssetWrite(t *testing.T, path, operation, point string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAssetWritePhaseRecovery$")
	// The child cannot run its own TempDir cleanup after SIGKILL.
	cmd.Env = append(os.Environ(), "TMPDIR="+filepath.Dir(path), "QBTC_ASSET_WRITE_DATABASE="+path,
		"QBTC_ASSET_WRITE_OPERATION="+operation, "QBTC_ASSET_WRITE_POINT="+point)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var lines []string
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		lines = append(lines, line)
		if line == "QBTC storage fault reached" {
			killErr := cmd.Process.Kill()
			waitErr := cmd.Wait()
			var exit *exec.ExitError
			if ctx.Err() != nil || killErr != nil || !errors.As(waitErr, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("expected SIGKILL at %s: kill %v, wait %v, context %v", point, killErr, waitErr, ctx.Err())
			}
			return
		}
	}
	cancel()
	err = cmd.Wait()
	t.Fatalf("missing %s marker: scan %v, wait %v, output %v", point, scanner.Err(), err, lines)
}
