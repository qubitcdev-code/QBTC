//go:build devnet_integration

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/nativelab"
)

// Hold both ports for every home until launch, below the ephemeral port range.
func nativeTestPorts(t *testing.T) (int, func()) {
	t.Helper()
	for range 64 {
		base := 15000 + 10*rand.IntN(1000)
		var held []net.Listener
		release := func() {
			for _, l := range held {
				_ = l.Close()
			}
			held = nil
		}
		for i := range 10 {
			l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", base+i))
			if err != nil {
				break
			}
			held = append(held, l)
		}
		if len(held) == 10 {
			t.Cleanup(release)
			return base, release
		}
		release()
	}
	t.Fatal("cannot reserve five loopback port pairs")
	return 0, nil
}

type nativeTestNode struct {
	home, endpoint string
	client         *rpc.HTTP
	cmd            *exec.Cmd
	done           chan error
	address        []byte
}

func (n *nativeTestNode) start(t *testing.T, binary string) {
	t.Helper()
	n.launch(t, exec.Command(binary, "start", "--experimental", "--home", n.home))
}

func (n *nativeTestNode) launch(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	log, err := os.OpenFile(filepath.Join(n.home, "process.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	n.cmd, n.done = cmd, done
	go func() { done <- cmd.Wait() }()
}

func (n *nativeTestNode) stop(t *testing.T) {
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
		t.Errorf("%s did not stop gracefully", n.home)
	}
	n.cmd = nil
}

func TestNativeLabLoopbackNetwork(t *testing.T) {
	runNativeNetwork(t, nativeCut{})
}

func runNativeNetwork(t *testing.T, cut nativeCut) {
	if testing.Short() {
		t.Skip("starts four validators and an observer")
	}
	dir := t.TempDir()
	root, binary := filepath.Join(dir, "network"), filepath.Join(dir, "qbtc-nativelab")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr.String())
		}
		return out
	}
	base, release := nativeTestPorts(t)
	run("init", "--experimental", "--root", root, "--port-base", strconv.Itoa(base))
	genesis := filepath.Join(root, "node4", "config", "genesis.json")
	raw, err := os.ReadFile(genesis)
	if err != nil {
		t.Fatal(err)
	}
	doc, manifest, err := nativelab.ParseEngineGenesis(raw)
	if err != nil {
		t.Fatal(err)
	}
	var nodes [5]nativeTestNode
	for i := range nodes {
		n := &nodes[i]
		n.home = filepath.Join(root, fmt.Sprintf("node%d", i))
		n.endpoint = fmt.Sprintf("http://127.0.0.1:%d", base+2*i+1)
		n.client, err = rpc.New(n.endpoint, "/websocket")
		if err != nil {
			t.Fatal(err)
		}
	}
	observer := &nodes[4]
	noSigner := func() {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(observer.home, "validator", "key.json")); !os.IsNotExist(err) {
			t.Fatalf("observer must have no validator key: %v", err)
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
		if i == 3 && cut.point != "" {
			cut.start(t, &nodes[i])
		} else {
			nodes[i].start(t, binary)
		}
	}

	slots := make(map[string]int)
	for i, v := range doc.Validators {
		slots[string(v.Address)] = i
	}
	// Return the highest observed tip only when every running node has caught up.
	wait := func(target int64) int64 {
		t.Helper()
		for {
			var high int64
			var last error
			seen := make(map[int]bool)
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
				if status.NodeInfo.Network != doc.ChainID || (i == 4 && v.VotingPower != 0) || (i < 4 && v.VotingPower != 1) {
					t.Fatalf("wrong chain or voting power on node%d", i)
				}
				if i < 4 {
					slot, ok := slots[string(v.Address)]
					if !ok || seen[slot] || (n.address != nil && !bytes.Equal(n.address, v.Address)) {
						t.Fatalf("unknown, duplicate or changed validator on node%d", i)
					}
					seen[slot] = true
					n.address = bytes.Clone(v.Address)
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
	audit := func(h int64) *nativelab.Report {
		t.Helper()
		wait(h + 1)
		r, err := nativelab.Replay(ctx, observer.client, manifest, h)
		if err != nil {
			t.Fatalf("observer replay at %d: %v", h, err)
		}
		return r
	}
	block := func(h int64) *types.Block {
		t.Helper()
		b, err := observer.client.Block(ctx, &h)
		if err != nil {
			t.Fatal(err)
		}
		return b.Block
	}

	// Verify each receipt against the observer's authenticated block, signed
	// successor and recipient balance. Use separate fresh destinations.
	var interrupted *nativelab.Report
	destinations := map[string]utxo.Amount{}
	spend := func(wallet string, anchor int64, from utxo.Hash, fees uint64) *nativelab.Report {
		t.Helper()
		to, err := createWallet(filepath.Join(dir, wallet+".recipient"))
		if err != nil {
			t.Fatal(err)
		}
		recipient := hex.EncodeToString(to[:])
		out := run("spend", "--experimental", "--genesis", genesis, "--rpc", nodes[0].endpoint,
			"--wallet", filepath.Join(root, wallet+".wallet"), "--height", strconv.FormatInt(anchor, 10), "--to", recipient)
		var receipt struct {
			Height int64       `json:"height"`
			Hash   string      `json:"tx_hash"`
			Amount utxo.Amount `json:"amount"`
		}
		if err := json.Unmarshal(out, &receipt); err != nil || receipt.Height <= anchor || receipt.Amount.IsZero() {
			t.Fatalf("invalid %s receipt %s: %v", wallet, out, err)
		}
		var event crashEvent
		if cut.wallet == wallet {
			event = cut.kill(t, &nodes[3], receipt.Height, receipt.Hash)
		}
		r := audit(receipt.Height)
		b := block(receipt.Height)
		hash, err := hex.DecodeString(receipt.Hash)
		if err != nil || !r.Includes(0, hash) || hex.EncodeToString(b.Hash()) != r.BlockHash || len(b.Txs) != 1 || !bytes.Equal(b.Txs[0].Hash(), hash) ||
			!bytes.HasPrefix(b.Txs[0], []byte("QNR1")) {
			t.Fatalf("observer did not confirm %s", out)
		}
		tx, err := utxo.DecodeTransaction(b.Txs[0][4:])
		if err != nil || len(tx.Inputs) != 1 || len(tx.Outputs) != 1 || utxo.OwnerID(tx.Witnesses[0].PublicKey) != from ||
			tx.Outputs[0].OwnerID != to || tx.Outputs[0].Amount != receipt.Amount ||
			r.Balances[recipient] != receipt.Amount || r.Burned != utxo.AmountFromUint64(fees) {
			t.Fatalf("unexpected %s transfer or fee: %s, %v", wallet, out, err)
		}
		destinations[recipient] = receipt.Amount
		if cut.wallet == wallet {
			checkNativeCheckpoint(t, nodes[3].home, raw, event, audit(receipt.Height-1), r)
			interrupted = r
		}
		t.Logf("%s spend: %s", wallet, out)
		return r
	}

	// The manifest contains four fixed validator records and one grant.
	const payoutOffset = 4 + 32 + 8 + ml.PubKeySize + 8
	firstOwner := utxo.Hash(manifest[payoutOffset : payoutOffset+32])
	grantOwner := utxo.Hash(manifest[len(manifest)-40 : len(manifest)-8])
	wait(3)
	slot := slots[string(nodes[3].address)]
	// A grant interruption can take the owner of reward0 offline. Confirm
	// spendable rewards and the target validator's vote before any payment.
	anchor := audit(2)
	for anchor.Rewards[0].Cmp(utxo.AmountFromUint64(1)) <= 0 || anchor.Participation[slot] != "commit" {
		anchor = audit(anchor.Height + 1)
	}
	grant := spend("grant", anchor.Height, grantOwner, 1)
	initial, err := utxo.ParseQBTC("100")
	if err != nil || grant.Issued["mining"] != initial || !grant.Balances[hex.EncodeToString(grantOwner[:])].IsZero() {
		t.Fatal("expected a fully spent 100 QBTC grant")
	}

	paid := spend("reward0", grant.Height, firstOwner, 2)

	if cut.point == "" {
		nodes[3].stop(t)
	} else if nodes[3].cmd != nil || interrupted == nil {
		t.Fatal("missed interruption")
	}
	// The block after shutdown may still reward the last pre-shutdown vote.
	start := wait(paid.Height+1) + 2
	before := audit(start)
	end := start + 2
	offline := audit(end)
	for offline.Gross == before.Gross {
		end++
		offline = audit(end)
	}
	for h := start + 1; h <= end; h++ {
		if audit(h).Participation[slot] != "absent" {
			t.Fatalf("node3 slot %d voted during outage at %d", slot, h-1)
		}
	}
	for i, reward := range offline.Rewards {
		if (i == slot && reward != before.Rewards[i]) || (i != slot && reward.Cmp(before.Rewards[i]) <= 0) {
			t.Fatalf("unexpected payout during outage for slot %d", i)
		}
	}
	t.Logf("node3 slot %d offline, rewards at %d and %d: %v -> %v", slot, start, end, before.Rewards, offline.Rewards)

	nodes[3].start(t, binary)
	h := wait(end + 1)
	if interrupted != nil {
		recovered, err := nativelab.Replay(ctx, nodes[3].client, manifest, interrupted.Height)
		requireOK(t, err)
		expected, err := json.Marshal(interrupted)
		requireOK(t, err)
		actual, err := json.Marshal(recovered)
		requireOK(t, err)
		if !bytes.Equal(expected, actual) {
			t.Fatal("interrupted execution differs on restarted validator")
		}
	}
	var final *nativelab.Report
	for {
		h++
		wait(h + 1)
		final = audit(h)
		if final.Participation[slot] == "commit" {
			if final.Rewards[slot].Cmp(offline.Rewards[slot]) > 0 {
				break
			}
		}
	}
	total, err := final.Outstanding.Add(final.Burned)
	if err != nil || total != final.Gross || final.Burned != utxo.AmountFromUint64(2) {
		t.Fatal("supply or fees changed unexpectedly across restart")
	}
	for address, amount := range destinations {
		if final.Balances[address] != amount {
			t.Fatalf("recipient %s balance changed after restart", address)
		}
	}
	if final.Issued["mining"] != initial || !final.Issued["reserve"].IsZero() {
		t.Fatal("genesis charge changed or reserve issued")
	}
	// Every CLI invocation authenticates its own replica from genesis to H+1.
	// Compare the full public report, excluding private replay bookkeeping.
	want, err := json.Marshal(final)
	if err != nil {
		t.Fatal(err)
	}
	for i := range nodes {
		path := filepath.Join(dir, fmt.Sprintf("node%d.qnr1", i))
		out := run("report", "--experimental", "--genesis", genesis, "--rpc", nodes[i].endpoint, "--height", strconv.FormatInt(h, 10), "--archive", path)
		var report nativelab.Report
		if err := json.Unmarshal(out, &report); err != nil {
			t.Fatalf("node%d report: %v", i, err)
		}
		got, err := json.Marshal(report)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("node%d report mismatch at %d: got %s, want %s", i, h, out, want)
		}
	}
	noSigner()
	for i := range nodes {
		nodes[i].stop(t)
	}
	if interrupted != nil {
		checkRecoveredHome(t, nodes[3].home, raw, interrupted, final)
	}
	for i := range nodes {
		path := filepath.Join(dir, fmt.Sprintf("node%d.qnr1", i))
		out := run("verify", "--experimental", "--genesis", genesis, "--height", strconv.FormatInt(h, 10), "--archive", path)
		if !bytes.Equal(bytes.TrimSpace(out), want) {
			t.Fatalf("node%d offline report mismatch", i)
		}
	}
	t.Logf("five authenticated reports agree after node3 resumed voting: %s", want)
}
