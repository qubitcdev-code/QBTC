//go:build devnet_integration

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/qubitcdev-code/QBTC/internal/assetlab"
)

type assetCut string

func TestAssetCommitRecovery(t *testing.T) {
	for _, point := range []assetCut{"finalize", "commit", "engine"} {
		t.Run(string(point), func(t *testing.T) { runAssetLabNetwork(t, true, point) })
	}
}

func (c assetCut) start(t *testing.T, n *assetTestNode, op string) {
	t.Helper()
	exe, err := os.Executable()
	requireOK(t, err)
	n.launch(t, exec.Command(exe, "-test.run=^TestAssetCrashChild$", "--", n.home, string(c), op))
}

func (c assetCut) kill(t *testing.T, n *assetTestNode, h int64, wire []byte) crashEvent {
	t.Helper()
	path := filepath.Join(n.home, "crash.json")
	deadline := time.After(20 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			var e crashEvent
			requireOK(t, json.Unmarshal(data, &e))
			if e.Point != string(c) || e.PID != n.cmd.Process.Pid || e.Height != h || !bytes.Equal(wire, e.Wire) {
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

func (c assetCut) recover(t *testing.T, ctx context.Context, nodes []assetTestNode, m *assetlab.Manifest, binary string, submitted map[int64][][]byte, h int64, wait func(int64) int64) {
	t.Helper()
	victim := &nodes[3]
	e := c.kill(t, victim, h, submitted[h][0])
	tx, err := assetlab.Decode(e.Wire)
	requireOK(t, err)
	before, err := assetlab.New(m.NetworkID(), m.Allocations())
	requireOK(t, err)
	for i := int64(1); i < h; i++ {
		requireOK(t, before.ApplyBlock(uint64(i), submitted[i]))
	}
	// ApplyBlock copies the maps before applying any change.
	after := *before
	requireOK(t, after.ApplyBlock(uint64(h), submitted[h]))
	checkAssetCheckpoint(t, victim.home, m, e, before, &after)
	baseline := wait(h + 1)
	if tx.Op == assetlab.Issue {
		c.start(t, victim, "transfer")
	} else {
		victim.start(t, binary)
	}
	wait(baseline + 1)
	// Every endpoint must authenticate the execution at the interruption height,
	// even after block sync has moved the tip beyond it.
	var reference *assetlab.Report
	for i := range nodes {
		report, err := assetlab.Replay(ctx, nodes[i].client, m, h)
		requireOK(t, err)
		if report.BlockHash != hex.EncodeToString(e.BlockHash) || report.AppHash != hex.EncodeToString(e.AppHash) ||
			report.ResultsHash != hex.EncodeToString(e.ResultsHash) || report.Burned != after.Burned ||
			len(report.Transactions) != len(submitted) || report.Transactions[len(submitted)-1].ID != hex.EncodeToString(tx.ID[:]) {
			t.Fatalf("node%d did not restore the interrupted transaction at %d", i, h)
		}
		if reference != nil && !reflect.DeepEqual(report, reference) {
			t.Fatalf("node%d disagrees at %d", i, h)
		}
		reference = report
	}
	rejected, err := victim.client.CheckTx(ctx, e.Wire)
	requireOK(t, err)
	if rejected.Code == 0 {
		t.Fatal("recovered validator accepted duplicate operation")
	}
	for vote := baseline + 1; vote <= baseline+20; vote++ {
		wait(vote + 1)
		proof, err := assetlab.Replay(ctx, nodes[4].client, m, vote)
		requireOK(t, err)
		if proof.Burned != after.Burned || !reflect.DeepEqual(reference.Transactions, proof.Transactions) ||
			!reflect.DeepEqual(reference.Owners, proof.Owners) || !reflect.DeepEqual(reference.Assets, proof.Assets) {
			t.Fatal("unexpected change after duplicate check")
		}
		if slices.Contains(proof.Voters, hex.EncodeToString(victim.address)) {
			t.Logf("SIGKILL point=%s op=%d height=%d tx=%x block=%x app=%x results=%x burned=%s restored_vote=%d", c, tx.Op, h, tx.ID, e.BlockHash, e.AppHash, e.ResultsHash, after.Burned, vote)
			return
		}
	}
	t.Fatal("recovered validator did not vote")
}
