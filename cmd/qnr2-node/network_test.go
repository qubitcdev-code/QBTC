//go:build devnet_integration

package main

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	rpc "github.com/cometbft/cometbft/rpc/client/http"
	sm "github.com/cometbft/cometbft/state"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func reservePorts(t *testing.T) (int, func()) {
	t.Helper()
	for range 64 {
		base := 15000 + 10*rand.IntN(1000)
		var listeners []net.Listener
		release := func() {
			for _, l := range listeners {
				l.Close()
			}
			listeners = nil
		}
		for i := range 10 {
			l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", base+i))
			if err != nil {
				break
			}
			listeners = append(listeners, l)
		}
		if len(listeners) == 10 {
			t.Cleanup(release)
			return base, release
		}
		release()
	}
	t.Fatal("failed to reserve ten local ports")
	return 0, nil
}

func TestLiveQNR2Restart(t *testing.T) {
	testLiveQNR2Restart(t, false, storageProfile{})
}

func TestCompactQNR2Restart(t *testing.T) {
	testLiveQNR2Restart(t, true, storageProfile{})
}

func TestResidentQNR2Restart(t *testing.T) {
	testLiveQNR2Restart(t, true, storageProfile{resident: true})
}

func TestPackedQNR2Restart(t *testing.T) {
	testLiveQNR2Restart(t, true, storageProfile{resident: true, packed: true})
}

func TestHeightJournalQNR2Restart(t *testing.T) {
	testLiveQNR2Restart(t, true, storageProfile{resident: true, packed: true, heightJournal: true})
}

func TestThroughputQNR2Restart(t *testing.T) {
	t.Run("flat", func(t *testing.T) {
		testLiveQNR2Restart(t, true, storageProfile{resident: true, packed: true}, "--throughput")
	})
	t.Run("height", func(t *testing.T) {
		testLiveQNR2Restart(t, true, storageProfile{resident: true, packed: true, heightJournal: true}, "--throughput")
	})
}

func testLiveQNR2Restart(t *testing.T, compact bool, profile storageProfile, startFlags ...string) {
	if testing.Short() {
		t.Skip("starts five local nodes")
	}
	dir := t.TempDir()
	binary, root := filepath.Join(dir, "qnr2-node"), filepath.Join(dir, "homes")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, output)
	}
	wallet := filepath.Join(dir, "qnr2-wallet")
	if compact {
		if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", wallet, "../qnr2-wallet").CombinedOutput(); err != nil {
			t.Fatalf("wallet build: %v %s", err, output)
		}
	}
	base, release := reservePorts(t)
	if _, err := initializeProfile(root, base, 1, compact, profile); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "coordinator", "genesis.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, manifest, err := qledger.ParseEngineGenesis(raw)
	if err != nil {
		t.Fatal(err)
	}
	genesis, err := sm.MakeGenesisState(doc)
	if err != nil {
		t.Fatal(err)
	}
	verifier := finality.Verifier{ChainID: doc.ChainID, AppVersion: qledger.AppVersion, Validators: genesis.Validators}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	var clients [5]*rpc.HTTP
	var processes [5]*exec.Cmd
	var recovered string
	start := func(i int, extra ...string) {
		home := filepath.Join(root, fmt.Sprintf("node%d", i))
		cmd := exec.CommandContext(ctx, binary, "start", "--experimental", "--home", home)
		cmd.Args = append(cmd.Args, startFlags...)
		cmd.Args = append(cmd.Args, extra...)
		if i == 3 && recovered != "" {
			cmd.Args = append(cmd.Args, "--snapshot-pin", recovered)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		processes[i] = cmd
	}
	stop := func(i int) {
		cmd := processes[i]
		if cmd == nil {
			return
		}
		processes[i] = nil
		_ = cmd.Process.Signal(syscall.SIGTERM)
		if err := cmd.Wait(); err != nil {
			t.Errorf("node %d stop: %v", i, err)
		}
	}
	defer func() {
		for i := range processes {
			stop(i)
		}
	}()
	release()
	for i := range clients {
		clients[i], err = rpc.New(fmt.Sprintf("http://127.0.0.1:%d", base+2*i+1), "/websocket")
		if err != nil {
			t.Fatal(err)
		}
		start(i)
	}
	wait := func(h int64) int64 {
		t.Helper()
		var high int64
		for i, c := range clients {
			if processes[i] == nil {
				continue
			}
			for {
				status, err := c.Status(ctx)
				if err == nil && !status.SyncInfo.CatchingUp && status.SyncInfo.LatestBlockHeight >= h {
					if status.NodeInfo.Network != doc.ChainID || (i == 4 && status.ValidatorInfo.VotingPower != 0) || (i < 4 && status.ValidatorInfo.VotingPower != 1) {
						t.Fatal("wrong network or power", i)
					}
					high = max(high, status.SyncInfo.LatestBlockHeight)
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("node %d did not reach %d: %v", i, h, err)
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		return high
	}
	crash := func() {
		t.Helper()
		if err := processes[3].Process.Kill(); err != nil {
			t.Fatal(err)
		}
		err := processes[3].Wait()
		processes[3] = nil
		failed, ok := err.(*exec.ExitError)
		if !ok || ctx.Err() != nil {
			t.Fatalf("expected validator kill before deadline, got %v", err)
		}
		status, ok := failed.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Fatalf("unexpected validator exit: %v", err)
		}
	}
	h := wait(3)
	if compact {
		h = wait(82)
		crash()
	} else {
		stop(3)
	}
	h = wait(h + 3)
	start(3)
	if compact {
		h = wait(max(98, h+1))
	}
	wait(h + 1)
	if !compact {
		h = exerciseObserverWAL(t, ctx, root, manifest, clients[validators], start, stop, wait)
		wait(h + 1)
	}
	if compact {
		for i, c := range clients {
			status, err := c.Status(ctx)
			if err != nil {
				t.Fatal(err)
			}
			old := int64(1)
			block, queryErr := c.Block(ctx, &old)
			if i == validators {
				if status.SyncInfo.EarliestBlockHeight != 1 || queryErr != nil || block == nil || block.Block == nil || block.Block.Height != 1 {
					t.Fatalf("observer lost its archive: %v", queryErr)
				}
				continue
			}
			if status.SyncInfo.EarliestBlockHeight < 33 || queryErr == nil {
				t.Fatalf("validator %d did not prune: %+v", i, status.SyncInfo)
			}
			if _, err := os.Lstat(filepath.Join(root, fmt.Sprintf("node%d", i), "data", "tx_index.db")); !os.IsNotExist(err) {
				t.Fatalf("unexpected validator index: %d", i)
			}
		}
	}
	if compact {
		// Save an independently authenticated successor before stopping
		// the observer. No RPC endpoint is needed by the inspection.
		next := h - 1
		signed, err := clients[4].Commit(ctx, &next)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifier.VerifyCommit(next, &signed.SignedHeader); err != nil {
			t.Fatal(err)
		}
		stop(3)
		stop(4)
		recovered = recoverCompact(t, binary, wallet, root, manifest, &signed.SignedHeader, profile)
		start(4)
		start(3)
		h = wait(h + 4)
		crash()
		h = wait(h + 3)
		start(3)
		h = wait(h + 2)
		wait(h + 1)
	}
	var expected []byte
	for i, c := range clients {
		signed, err := c.Commit(ctx, &h)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifier.VerifyCommit(h, &signed.SignedHeader); err != nil {
			t.Fatal(i, err)
		}
		hash := signed.Header.Hash()
		if i == 0 {
			expected = hash
		}
		if !bytes.Equal(expected, hash) {
			t.Fatal("signed header mismatch", i)
		}
	}
	if profile.heightJournal {
		// The restored validator uses a separate portable database. All
		// five original stores must retain their per-height layout.
		for i := range processes {
			stop(i)
			path := filepath.Join(root, fmt.Sprintf("node%d", i), "data", "qnr2.db")
			checkReplicaProfile(t, path, manifest, [32]byte{}, profile)
		}
	}
}
