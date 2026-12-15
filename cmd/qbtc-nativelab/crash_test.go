//go:build devnet_integration

package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/cometbft/cometbft/types"
)

type nativeCut struct{ point, wallet string }

func TestNativeLiveRecovery(t *testing.T) {
	for _, point := range []string{"finalize", "commit", "engine"} {
		for _, wallet := range []string{"grant", "reward0"} {
			t.Run(point+"/"+wallet, func(t *testing.T) {
				runNativeNetwork(t, nativeCut{point, wallet})
			})
		}
	}
}

func (c nativeCut) start(t *testing.T, n *nativeTestNode) {
	t.Helper()
	exe, err := os.Executable()
	requireOK(t, err)
	n.launch(t, exec.Command(exe, "-test.run=^TestNativeCrashChild$", "--", n.home, c.point, c.wallet))
}

func (c nativeCut) kill(t *testing.T, n *nativeTestNode, h int64, hash string) crashEvent {
	t.Helper()
	path := filepath.Join(n.home, "crash.json")
	deadline := time.After(20 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var e crashEvent
			requireOK(t, json.Unmarshal(data, &e))
			if e.Point != c.point || e.PID != n.cmd.Process.Pid || e.Height != h || hex.EncodeToString(types.Tx(e.Wire).Hash()) != hash {
				t.Fatal("wrong interruption marker")
			}
			requireOK(t, n.cmd.Process.Kill())
			var exit error
			select {
			case exit = <-n.done:
			case <-time.After(10 * time.Second):
				n.cmd = nil
				t.Fatal("validator did not exit after SIGKILL")
			}
			n.cmd = nil
			var status *exec.ExitError
			if !errors.As(exit, &status) || status.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("expected SIGKILL: %v", exit)
			}
			requireOK(t, os.Remove(path))
			return e
		}
		if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case exit := <-n.done:
			n.cmd = nil
			t.Fatalf("validator exited before interruption: %v", exit)
		case <-deadline:
			t.Fatal("missing interruption marker")
		case <-time.After(25 * time.Millisecond):
		}
	}
}
