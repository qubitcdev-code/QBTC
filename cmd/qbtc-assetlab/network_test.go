package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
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
		// Keep all ten ports below the default Linux and macOS ephemeral
		// ranges. A peer dialing during startup can otherwise consume a
		// released listener port before the corresponding node binds it.
		base := 15000 + 10*rand.IntN(1000)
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
	t.Fatal("no contiguous loopback port range available")
	return 0, nil
}

func TestAssetTestPorts(t *testing.T) {
	base, _ := assetTestPorts(t)
	other, _ := assetTestPorts(t)
	for _, start := range []int{base, other} {
		if start < 1024 || start+9 >= 32768 {
			t.Fatalf("unexpected port range starting at %d", start)
		}
		for port := start; port < start+10; port++ {
			if l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
				l.Close()
				t.Fatalf("port %d was not reserved", port)
			}
		}
	}
	if base < other+10 && other < base+10 {
		t.Fatal("overlapping node port ranges")
	}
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
	n.launch(t, exec.Command(binary, "start", "--experimental", "--home", n.home))
}

func (n *assetTestNode) launch(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	log, err := os.OpenFile(filepath.Join(n.home, "process.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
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
	runAssetLabNetwork(t, false, nil)
}

func TestAssetLabEconomics(t *testing.T) {
	runAssetLabNetwork(t, true, nil)
}

type labPayment struct {
	Transport string `json:"transport_hash"`
	Index     int    `json:"index"`
	ID        string `json:"id"`
	Fee       string `json:"fee"`
	Height    int64  `json:"height"`
}

type labBalance struct {
	Native string            `json:"native"`
	Assets map[string]string `json:"assets"`
}

type labReport struct {
	Height       int64                 `json:"height"`
	ChainID      string                `json:"chain_id"`
	BlockHash    string                `json:"block_hash"`
	AppHash      string                `json:"app_hash"`
	ResultsHash  string                `json:"results_hash"`
	NativeSupply string                `json:"native_supply"`
	Burned       string                `json:"burned"`
	Assets       map[string]string     `json:"assets"`
	Owners       map[string]labBalance `json:"owners"`
	Transactions []labPayment          `json:"transactions"`
}

// Integration tests can replace the fourth validator with an instrumented child.
type labRecovery interface {
	start(*testing.T, *assetTestNode, string)
	recover(*testing.T, context.Context, []assetTestNode, *assetlab.Manifest, string, map[int64][][]byte, int64, func(int64) int64)
}

func runAssetLabNetwork(t *testing.T, economics bool, recovery labRecovery) {
	t.Helper()
	if testing.Short() {
		t.Skip("launches four validators and an observer")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "qbtc-assetlab")
	root := filepath.Join(dir, "lab")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build asset lab: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	wallet := func(path string) utxo.Hash {
		t.Helper()
		out, err := exec.CommandContext(ctx, binary, "wallet-init", "--experimental", "--wallet", path).Output()
		if err != nil {
			t.Fatalf("initialize disposable wallet: %v", err)
		}
		var created struct {
			OwnerID string `json:"owner_id"`
		}
		if err := json.Unmarshal(out, &created); err != nil {
			t.Fatal(err)
		}
		owner, err := hex.DecodeString(created.OwnerID)
		if err != nil || len(owner) != len(utxo.Hash{}) || created.OwnerID != hex.EncodeToString(owner) {
			t.Fatal("wallet-init returned an invalid owner ID")
		}
		return utxo.Hash(owner)
	}
	walletA, walletB := filepath.Join(dir, "a.key"), filepath.Join(dir, "b.key")
	a := wallet(walletA)
	owners := hex.EncodeToString(a[:])
	var b utxo.Hash
	if economics {
		b = wallet(walletB)
		if a == b {
			t.Fatal("wallet-init reused the same owner")
		}
		owners += "," + hex.EncodeToString(b[:])
	}
	base, release := assetTestPorts(t)
	if out, err := exec.CommandContext(ctx, binary, "init", "--experimental", "--root", root,
		"--owner", owners, "--port-base", strconv.Itoa(base)).CombinedOutput(); err != nil {
		t.Fatalf("initialize asset lab: %v\n%s", err, out)
	}
	genesis := filepath.Join(root, "node0", "config", "genesis.json")
	raw, err := os.ReadFile(genesis)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := assetlab.ParseEngineGenesis(raw)
	if err != nil {
		t.Fatal(err)
	}
	allocations := manifest.Allocations()
	if len(allocations) == 0 || allocations[0].OwnerID != a ||
		(economics && (len(allocations) != 2 || allocations[1].OwnerID != b)) {
		t.Fatal("unexpected allocations for the fresh owners")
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
		if i == 3 && recovery != nil {
			recovery.start(t, &nodes[i], "issue")
		} else {
			nodes[i].start(t, binary)
		}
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
	// Track the exact submitted bytes at independently proven inclusion
	// heights for a local replay without using the report's transaction list.
	submitted := make(map[int64][][]byte)
	var payments []labPayment
	type paymentResult struct {
		Status    string `json:"status"`
		ID        string `json:"id"`
		Asset     string `json:"asset"`
		Fee       string `json:"fee"`
		Quantity  string `json:"quantity"`
		Owner     string `json:"owner_id"`
		Recipient string `json:"recipient"`
		Height    int64  `json:"height"`
		Transport string `json:"transport_hash"`
	}
	submit := func(body assetlab.Body, wallet string, owner utxo.Hash) assetlab.Transaction {
		t.Helper()
		status, err := nodes[0].client.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		anchor := status.SyncInfo.LatestBlockHeight - 1
		operation := "issue"
		if body.Op == assetlab.Transfer {
			operation = "transfer"
		}
		recipient := hex.EncodeToString(body.Recipient[:])
		args := []string{operation, "--experimental", "--genesis", genesis,
			"--rpc", fmt.Sprintf("http://127.0.0.1:%d", base+1), "--wallet", wallet,
			"--height", strconv.FormatInt(anchor, 10), "--quantity", body.Quantity.String(), "--fee", body.Fee.String()}
		if body.Op == assetlab.Transfer {
			args = append(args, "--asset", hex.EncodeToString(body.Asset[:]), "--recipient", recipient)
		}
		run := func(args []string, phase string) paymentResult {
			t.Helper()
			cmd := exec.CommandContext(ctx, binary, args...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s %s: %v: %s", operation, phase, err, stderr.String())
			}
			var result paymentResult
			if err := json.Unmarshal(out, &result); err != nil {
				t.Fatal(err)
			}
			if result.Status != phase || result.Fee != body.Fee.String() || result.Quantity != body.Quantity.String() ||
				result.Owner != hex.EncodeToString(owner[:]) || result.Recipient != recipient {
				t.Fatalf("unexpected %s %s result: %+v", operation, phase, result)
			}
			return result
		}
		preview := run(args, "preview")
		args = append(args, "--submit")
		start := time.Now()
		confirmed := run(args, "confirmed")
		elapsed := time.Since(start)
		if preview.Height != 0 || confirmed.Height <= anchor || preview.ID != confirmed.ID || preview.Asset != confirmed.Asset ||
			preview.Transport != confirmed.Transport {
			t.Fatalf("preview and confirmation disagree: %+v, %+v", preview, confirmed)
		}
		transport, err := hex.DecodeString(confirmed.Transport)
		if err != nil || len(transport) != sha256.Size || hex.EncodeToString(transport) != confirmed.Transport {
			t.Fatal("invalid confirmed transport hash")
		}
		if body.Op == assetlab.Issue {
			// Replay the original request, including its pre-issuance height.
			// A stale preview must never be treated as a second issuance.
			out, err := exec.CommandContext(ctx, binary, args...).Output()
			if _, rejected := err.(*exec.ExitError); !rejected || ctx.Err() != nil || len(out) != 0 {
				t.Fatalf("duplicate issuance must fail without a receipt: %v", err)
			}
		}
		for {
			found, err := nodes[4].client.Tx(ctx, transport, true)
			if err != nil {
				select {
				case <-ctx.Done():
					t.Fatalf("observer did not index %s: %v", confirmed.ID, err)
				case <-time.After(150 * time.Millisecond):
					continue
				}
			}
			wire := found.Tx
			tx, err := assetlab.Decode(wire)
			if err != nil {
				t.Fatal(err)
			}
			asset := body.Asset
			if body.Op == assetlab.Issue {
				asset = tx.IssuedID
			}
			if tx.Owner != owner || confirmed.ID != hex.EncodeToString(tx.ID[:]) || confirmed.Asset != hex.EncodeToString(asset[:]) ||
				tx.Network != body.Network || tx.Op != body.Op || tx.Recipient != body.Recipient || tx.Asset != body.Asset ||
				tx.Quantity != body.Quantity || tx.Fee != body.Fee || tx.Change != body.Change ||
				tx.Native != body.Native || !slices.Equal(tx.Tokens, body.Tokens) {
				t.Fatalf("observer transaction does not match the requested %s", operation)
			}
			h := found.Height
			if h != confirmed.Height || !bytes.Equal(found.Hash, transport) || !bytes.Equal(wire.Hash(), transport) {
				t.Fatalf("observer transaction disagrees with %s confirmation", operation)
			}
			submitted[h] = [][]byte{wire}
			if recovery != nil && len(payments) < 2 {
				recovery.recover(t, ctx, nodes, manifest, binary, submitted, h, wait)
			}
			wait(h + 1)
			block, next := signed(4, h), signed(4, h+1)
			if !bytes.Equal(found.Proof.Data, wire) || found.Proof.Validate(block.DataHash) != nil ||
				!block.Commit.BlockID.Equals(next.LastBlockID) ||
				!bytes.Equal(next.LastResultsHash, state.TxResultsHash([]*abci.ExecTxResult{{}})) {
				t.Fatalf("observer failed to confirm the exact transaction at height %d", h)
			}
			t.Logf("%s %x height %d fee %s confirmed by CLI after %s", operation, tx.ID, h, body.Fee, elapsed)
			payments = append(payments, labPayment{Transport: confirmed.Transport, ID: hex.EncodeToString(tx.ID[:]), Fee: body.Fee.String(), Height: h})
			return tx
		}
	}
	wait(3)
	n := utxo.AmountFromUint64
	network := manifest.NetworkID()
	funding := sha256.Sum256(append([]byte("QBTC/LAB/genesis/1\x00"), network[:]...))
	var issue, move assetlab.Transaction
	if economics {
		issue = submit(assetlab.Body{Network: network, Op: assetlab.Issue, Recipient: a,
			Quantity: n(1000), Fee: n(10), Change: n(90), Native: utxo.Outpoint{TxID: funding}}, walletA, a)
	}
	if recovery == nil {
		nodes[3].stop(t)
	}
	baseline := wait(3)
	if economics {
		move = submit(assetlab.Body{Network: network, Op: assetlab.Transfer, Asset: issue.IssuedID, Recipient: b,
			Quantity: n(250), Fee: n(2), Change: n(88), Native: utxo.Outpoint{TxID: issue.ID},
			Tokens: []utxo.Outpoint{{TxID: issue.ID, Index: 1}}}, walletA, a)
		if payments[1].Height <= baseline {
			t.Fatal("payment predates the outage")
		}
	}
	var successor *types.SignedHeader
	if recovery == nil {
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
		for height := offlineTip + 2; successor == nil; height++ {
			wait(height + 1)
			header := signed(0, height)
			for _, vote := range header.Commit.Signatures {
				if vote.BlockIDFlag == types.BlockIDFlagCommit && bytes.Equal(vote.ValidatorAddress, nodes[3].address) {
					successor = header
				}
			}
		}
	} else {
		successor = signed(4, payments[1].Height+1)
	}
	h := successor.Height - 1
	wantResults := state.TxResultsHash(nil)
	if economics {
		submit(assetlab.Body{Network: network, Op: assetlab.Transfer, Asset: issue.IssuedID, Recipient: a,
			Quantity: n(1), Fee: n(1), Change: n(99), Native: utxo.Outpoint{TxID: funding, Index: 1},
			Tokens: []utxo.Outpoint{{TxID: move.ID, Index: 1}}}, walletB, b)
		h = payments[2].Height
		successor = signed(4, h+1)
		wantResults = state.TxResultsHash([]*abci.ExecTxResult{{}})
	}
	expected, err := assetlab.New(network, allocations)
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= h; i++ {
		if err := expected.ApplyBlock(uint64(i), submitted[i]); err != nil {
			t.Fatal(err)
		}
	}
	wantApp := expected.AppHash()
	for i := range nodes {
		block, next := signed(i, h), signed(i, h+1)
		t.Logf("node%d height %d block %s AppHash %s results %s", i, h, block.Commit.BlockID.Hash, next.AppHash, next.LastResultsHash)
		if !block.Commit.BlockID.Equals(next.LastBlockID) || !block.Commit.BlockID.Equals(successor.LastBlockID) ||
			!bytes.Equal(next.AppHash, wantApp[:]) || !bytes.Equal(next.LastResultsHash, wantResults) {
			t.Fatalf("node%d disagrees at height %d: block %X, AppHash %X, results %X", i, h, block.Commit.BlockID.Hash, next.AppHash, next.LastResultsHash)
		}
	}
	noSigner()
	if !economics {
		return
	}
	asset := hex.EncodeToString(issue.IssuedID[:])
	want := labReport{
		Height: h, ChainID: manifest.ChainID(), BlockHash: hex.EncodeToString(successor.LastBlockID.Hash),
		AppHash: hex.EncodeToString(wantApp[:]), ResultsHash: hex.EncodeToString(wantResults),
		NativeSupply: "200", Burned: "13", Assets: map[string]string{asset: "1000"},
		Owners: map[string]labBalance{
			hex.EncodeToString(a[:]): {Native: "88", Assets: map[string]string{asset: "751"}},
			hex.EncodeToString(b[:]): {Native: "99", Assets: map[string]string{asset: "249"}},
		},
		Transactions: payments,
	}
	var reference []byte
	for i := range nodes {
		endpoint := fmt.Sprintf("http://127.0.0.1:%d", base+2*i+1)
		cmd := exec.CommandContext(ctx, binary, "report", "--experimental", "--genesis", genesis, "--rpc", endpoint, "--height", strconv.FormatInt(h, 10))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node%d report: %v\n%s", i, err, out)
		}
		if i == 0 {
			reference = out
			t.Logf("authenticated report: %s", out)
		} else if !bytes.Equal(reference, out) {
			t.Fatalf("node%d returned different report bytes", i)
		}
		var got labReport
		if err := json.Unmarshal(out, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("node%d report mismatch: got %s, want %+v, error %v", i, out, want, err)
		}
	}
}
