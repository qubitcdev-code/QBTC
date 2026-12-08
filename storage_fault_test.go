//go:build boltfault

package utxo

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	gofail "go.etcd.io/gofail/runtime"
)

const faultReached = "QBTC storage fault reached"

func TestWritePhaseRecovery(t *testing.T) {
	f := newFixture()
	block := Block{Height: 1, Hash: Hash{1}, Transactions: [][]byte{f.transfer(t)}}
	if path := os.Getenv("QBTC_FAULT_DATABASE"); path != "" {
		l, err := Open(path, f.genesis)
		if err != nil {
			t.Fatal(err)
		}
		point := os.Getenv("QBTC_FAULT_POINT")
		if err := gofail.Enable(point, `return("terminate")`); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("QBTC_FAULT_GENESIS") == "true" {
			_, err = l.InitChain(f.genesis)
		} else {
			_, err = l.CommitBlock(block)
		}
		t.Fatalf("commit returned before the parent terminated the process: %v", err)
	}

	dir := t.TempDir()
	reference := openInitialized(t, filepath.Join(dir, "reference.db"), f.genesis)
	initial := snapshot(t, reference)
	want, err := reference.CommitBlock(block)
	if err != nil {
		t.Fatal(err)
	}
	committed := snapshot(t, reference)

	for _, operation := range []string{"genesis", "block"} {
		for _, point := range []string{"beforeSyncDataPages", "beforeSyncMetaPage"} {
			t.Run(operation+"/"+point, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "ledger.db")
				l, err := Open(path, f.genesis)
				if err != nil {
					t.Fatal(err)
				}
				if operation == "block" {
					if _, err := l.InitChain(f.genesis); err != nil {
						t.Fatal(err)
					}
				}
				if err := l.Close(); err != nil {
					t.Fatal(err)
				}
				terminateAtWrite(t, path, point, operation == "genesis")

				l, err = Open(path, f.genesis)
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
				info, err := l.Info()
				if err != nil {
					t.Fatal(err)
				}
				if operation == "genesis" {
					if info.Initialized {
						if point == "beforeSyncDataPages" {
							t.Fatal("genesis became visible before its metadata was written")
						}
						assertUnchanged(t, l, initial)
					} else if info != (State{}) {
						t.Fatalf("partial genesis metadata: %+v", info)
					}
					if got, err := l.InitChain(f.genesis); err != nil || got != initial.AppHash {
						t.Fatalf("genesis recovery: %x, error %v", got, err)
					}
					assertUnchanged(t, l, initial)
				} else if info.Height == 1 {
					if point == "beforeSyncDataPages" {
						t.Fatal("block became visible before its metadata was written")
					}
					assertUnchanged(t, l, committed)
				} else {
					assertUnchanged(t, l, initial)
				}

				for range 2 {
					if got, err := l.CommitBlock(block); err != nil || got != want {
						t.Fatalf("block recovery: %+v, want %+v, error %v", got, want, err)
					}
					assertUnchanged(t, l, committed)
				}
			})
		}
	}
}

func terminateAtWrite(t *testing.T, path, point string, genesis bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWritePhaseRecovery$")
	cmd.Env = append(os.Environ(), "QBTC_FAULT_DATABASE="+path, "QBTC_FAULT_POINT="+point,
		fmt.Sprintf("QBTC_FAULT_GENESIS=%t", genesis))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var output []string
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		output = append(output, line)
		if strings.Contains(line, faultReached) {
			killErr := cmd.Process.Kill()
			waitErr := cmd.Wait()
			var exit *exec.ExitError
			if killErr != nil || !errors.As(waitErr, &exit) || exit.Exited() {
				t.Fatalf("expected process termination at %s: kill %v, wait %v", point, killErr, waitErr)
			}
			return
		}
	}
	err = cmd.Wait()
	t.Fatalf("did not reach %s: %v, output %v", point, err, output)
}

func TestUncertainCommitRequiresReopen(t *testing.T) {
	f := newFixture()
	block := Block{Height: 1, Hash: Hash{1}, Transactions: [][]byte{f.transfer(t)}}
	for _, genesis := range []bool{true, false} {
		t.Run(fmt.Sprintf("genesis=%t", genesis), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger.db")
			l, err := Open(path, f.genesis)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if !genesis {
				if _, err := l.InitChain(f.genesis); err != nil {
					t.Fatal(err)
				}
			}

			if err := gofail.Enable("beforeSyncMetaPage", `return("injected metadata sync error")`); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { gofail.Disable("beforeSyncMetaPage") })
			if genesis {
				_, err = l.InitChain(f.genesis)
			} else {
				_, err = l.CommitBlock(block)
			}
			if !errors.Is(err, ErrCommitUncertain) || !strings.Contains(err.Error(), "injected metadata sync error") {
				t.Fatalf("expected the metadata write to fail safely, got %v", err)
			}
			if err := gofail.Disable("beforeSyncMetaPage"); err != nil {
				t.Fatal(err)
			}

			if state, err := l.Info(); state != (State{}) || !errors.Is(err, ErrCommitUncertain) {
				t.Fatalf("Info exposed uncertain state: %+v, error %v", state, err)
			}
			if state, err := l.Snapshot(); state.Initialized || !errors.Is(err, ErrCommitUncertain) {
				t.Fatalf("Snapshot exposed uncertain state: %+v, error %v", state, err)
			}
			if _, err := l.InitChain(f.genesis); !errors.Is(err, ErrCommitUncertain) {
				t.Fatalf("initialization retry after write failure: %v", err)
			}
			if _, err := l.CommitBlock(block); !errors.Is(err, ErrCommitUncertain) {
				t.Fatalf("block retry after write failure: %v", err)
			}

			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(path, f.genesis)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if genesis {
				if _, err := reopened.InitChain(f.genesis); err != nil {
					t.Fatal(err)
				}
			}
			first, err := reopened.CommitBlock(block)
			if err != nil {
				t.Fatal(err)
			}
			after := snapshot(t, reopened)
			replay, err := reopened.CommitBlock(block)
			if err != nil || replay != first || after.BurnedFees != AtomicUnitsPerQBTC {
				t.Fatalf("replay after reopen: %+v, state %+v, error %v", replay, after.State, err)
			}
			assertUnchanged(t, reopened, after)
		})
	}
}

func TestReadsWaitForMetadataSync(t *testing.T) {
	f := newFixture()
	l := openInitialized(t, filepath.Join(t.TempDir(), "ledger.db"), f.genesis)
	block := Block{Height: 1, Hash: Hash{1}, Transactions: [][]byte{f.transfer(t)}}
	entered := make(chan struct{})
	release := make(chan struct{})
	bolt.QBTCBeforeMetaSync = func() {
		close(entered)
		<-release
	}
	defer func() { bolt.QBTCBeforeMetaSync = nil }()
	commitDone := make(chan error, 1)
	go func() {
		_, err := l.CommitBlock(block)
		commitDone <- err
	}()
	select {
	case <-entered:
	case err := <-commitDone:
		t.Fatalf("commit returned before the metadata synchronization hook: %v", err)
	}

	type response struct {
		state State
		err   error
	}
	readStarted := make(chan struct{})
	readDone := make(chan response, 1)
	go func() {
		close(readStarted)
		state, err := l.Info()
		readDone <- response{state, err}
	}()
	<-readStarted

	var early *response
	select {
	case result := <-readDone:
		early = &result
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-commitDone; err != nil {
		t.Fatal(err)
	}
	if early != nil {
		t.Fatalf("Info returned before metadata synchronization: %+v, error %v", early.state, early.err)
	}
	if result := <-readDone; result.err != nil || result.state.Height != block.Height {
		t.Fatalf("Info after synchronization: %+v, error %v", result.state, result.err)
	}
}
