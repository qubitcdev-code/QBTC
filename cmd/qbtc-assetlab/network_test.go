package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
)

// Reserve all five loopback port pairs until immediately before startup.
func assetTestPorts(t *testing.T) (int, func()) {
	t.Helper()
	for range 64 {
		var listeners []net.Listener
		release := func() {
			for _, l := range listeners {
				l.Close()
			}
		}
		base := 0
		for i := range 10 {
			l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", base+i))
			if err != nil {
				if i == 0 {
					t.Fatal(err)
				}
				break
			}
			listeners = append(listeners, l)
			if i == 0 {
				base = l.Addr().(*net.TCPAddr).Port
				if base > 65526 {
					break
				}
			}
		}
		if len(listeners) == 10 {
			t.Cleanup(release)
			return base, release
		}
		release()
	}
	t.Fatal("no contiguous loopback port range available")
	return 0, nil
}

type assetTestNode struct {
	home    string
	client  *rpc.HTTP
	cmd     *exec.Cmd
	done    chan error
	address []byte
}

func (n *assetTestNode) start(t *testing.T, binary string) {
	t.Helper()
	log, err := os.OpenFile(filepath.Join(n.home, "process.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd := exec.Command(binary, "start", "--experimental", "--home", n.home)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	n.cmd, n.done = cmd, done
	go func() { done <- cmd.Wait() }()
}

func (n *assetTestNode) stop(t *testing.T) {
	t.Helper()
	if n.cmd == nil {
		return
	}
	if err := n.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Errorf("stop %s: %v", n.home, err)
	}
	select {
	case err := <-n.done:
		if err != nil {
			t.Errorf("%s exited with %v", n.home, err)
		}
	case <-time.After(10 * time.Second):
		_ = n.cmd.Process.Kill()
		<-n.done
		t.Errorf("%s did not stop on SIGTERM", n.home)
	}
	n.cmd = nil
}

func TestAssetLabLoopbackNetwork(t *testing.T) {
	if testing.Short() {
		t.Skip("launches four validators and an observer")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "qbtc-assetlab")
	root := filepath.Join(dir, "lab")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build asset lab: %v\n%s", err, out)
	}
	pub, _, err := mldsa65.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	owner := utxo.OwnerID([mldsa65.PublicKeySize]byte(pub.Bytes()))
	base, release := assetTestPorts(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, binary, "init", "--experimental", "--root", root,
		"--owner", fmt.Sprintf("%x", owner), "--port-base", strconv.Itoa(base)).CombinedOutput(); err != nil {
		t.Fatalf("initialize asset lab: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(root, "node0", "config", "genesis.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := assetlab.ParseEngineGenesis(raw)
	if err != nil {
		t.Fatal(err)
	}
	if allocations := manifest.Allocations(); len(allocations) == 0 || allocations[0].OwnerID != owner {
		t.Fatal("missing allocation for the fresh owner")
	}
	var validators []*types.Validator
	for _, v := range manifest.CometGenesis().Validators {
		validators = append(validators, types.NewValidator(v.PubKey, v.Power))
	}
	trusted := types.NewValidatorSet(validators)
	nodes := make([]assetTestNode, 5)
	for i := range nodes {
		n := &nodes[i]
		n.home = filepath.Join(root, fmt.Sprintf("node%d", i))
		n.client, err = rpc.New(fmt.Sprintf("http://127.0.0.1:%d", base+2*i+1), "/websocket")
		if err != nil {
			t.Fatal(err)
		}
	}
	noSigner := func() {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(nodes[4].home, "validator", "key.json")); !os.IsNotExist(err) {
			t.Fatalf("observer must not have a validator key: %v", err)
		}
	}
	noSigner()
	t.Cleanup(func() {
		for i := range nodes {
			nodes[i].stop(t)
		}
		if t.Failed() {
			for i := range nodes {
				log, _ := os.ReadFile(filepath.Join(nodes[i].home, "process.log"))
				t.Logf("node%d log tail:\n%s", i, log[max(0, len(log)-4096):])
			}
		}
	})
	release()
	for i := range nodes {
		nodes[i].start(t, binary)
	}

	// Wait for every running process to pass the target, keeping its identity
	// across restarts. Return the highest observed tip as the next baseline.
	wait := func(target int64) int64 {
		t.Helper()
		for {
			var high int64
			var last error
			seen := make(map[string]bool)
			for i := range nodes {
				n := &nodes[i]
				if n.cmd == nil {
					continue
				}
				select {
				case err := <-n.done:
					n.cmd = nil
					t.Fatalf("node%d exited early: %v", i, err)
				default:
				}
				call, end := context.WithTimeout(ctx, 2*time.Second)
				status, err := n.client.Status(call)
				end()
				if err != nil {
					last = fmt.Errorf("node%d: %w", i, err)
					continue
				}
				s := status.SyncInfo
				if s.CatchingUp || s.LatestBlockHeight < target {
					last = fmt.Errorf("node%d at %d, catching up %t", i, s.LatestBlockHeight, s.CatchingUp)
					continue
				}
				high = max(high, s.LatestBlockHeight)
				v := status.ValidatorInfo
				if status.NodeInfo.Network != manifest.ChainID() || (i == 4 && v.VotingPower != 0) || (i < 4 && v.VotingPower != 1) {
					t.Fatalf("unexpected node%d chain or voting power: %s, %d", i, status.NodeInfo.Network, v.VotingPower)
				}
				if i < 4 {
					if !trusted.HasAddress(v.Address) || seen[string(v.Address)] || (n.address != nil && !bytes.Equal(n.address, v.Address)) {
						t.Fatalf("node%d validator identity is unknown, duplicated or changed", i)
					}
					n.address = bytes.Clone(v.Address)
					seen[string(v.Address)] = true
				}
			}
			if last == nil {
				return high
			}
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for height %d: %v", target, last)
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
	signed := func(i int, h int64) *types.SignedHeader {
		t.Helper()
		result, err := nodes[i].client.Commit(ctx, &h)
		if err != nil {
			t.Fatalf("node%d commit %d: %v", i, h, err)
		}
		header := &result.SignedHeader
		if err := header.ValidateBasic(manifest.ChainID()); err != nil {
			t.Fatal(err)
		}
		if header.Height != h || header.Version.App != assetlab.Schema || !bytes.Equal(header.ValidatorsHash, trusted.Hash()) {
			t.Fatalf("unexpected node%d header at %d", i, h)
		}
		if err := trusted.VerifyCommit(manifest.ChainID(), header.Commit.BlockID, h, header.Commit); err != nil {
			t.Fatal(err)
		}
		return header
	}
	wait(3)
	nodes[3].stop(t)
	baseline := wait(3)
	offlineTip := wait(baseline + 3)
	// The observer must have a quorum from the three remaining validators
	// on a block produced strictly after shutdown.
	offline := signed(4, baseline+2)
	t.Logf("outage block %d: %X", offline.Height, offline.Commit.BlockID.Hash)
	for _, vote := range offline.Commit.Signatures {
		if bytes.Equal(vote.ValidatorAddress, nodes[3].address) {
			t.Fatal("stopped validator signed the outage block")
		}
	}
	nodes[3].start(t, binary)

	// A canonical signed successor commits to the execution block and its
	// state and results. Wait for the returning validator to vote again.
	var successor *types.SignedHeader
	for height := offlineTip + 2; successor == nil; height++ {
		wait(height + 1)
		header := signed(0, height)
		for _, vote := range header.Commit.Signatures {
			if vote.BlockIDFlag == types.BlockIDFlagCommit && bytes.Equal(vote.ValidatorAddress, nodes[3].address) {
				successor = header
			}
		}
	}
	h := successor.Height - 1
	empty, err := assetlab.New(manifest.NetworkID(), manifest.Allocations())
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= h; i++ {
		if err := empty.ApplyBlock(uint64(i), nil); err != nil {
			t.Fatal(err)
		}
	}
	wantApp := empty.AppHash()
	for i := range nodes {
		block, next := signed(i, h), signed(i, h+1)
		t.Logf("node%d height %d block %s AppHash %s results %s", i, h, block.Commit.BlockID.Hash, next.AppHash, next.LastResultsHash)
		if !block.Commit.BlockID.Equals(next.LastBlockID) || !block.Commit.BlockID.Equals(successor.LastBlockID) ||
			!bytes.Equal(next.AppHash, wantApp[:]) || !bytes.Equal(next.LastResultsHash, state.TxResultsHash(nil)) {
			t.Fatalf("node%d disagrees at height %d: block %X, AppHash %X, results %X", i, h, block.Commit.BlockID.Hash, next.AppHash, next.LastResultsHash)
		}
	}
	noSigner()
}
