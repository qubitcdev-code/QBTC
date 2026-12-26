//go:build devnet_integration

package devnet

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/privval"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

type binaryValidatorEntry struct {
	PublicKey string `json:"public_key"`
	Power     int    `json:"power"`
}

type binaryAllocation struct {
	Amount        string `json:"amount"`
	ConditionType int    `json:"condition_type"`
	OwnerID       string `json:"owner_id"`
}

func binaryValidatorStartArgs(n *localNode) []string {
	return []string{"start", "--validator", "--allow-duplicate-ip", "--home", n.home,
		"--peers", n.settings.Peers, "--rpc-listen", n.settings.RPC, "--p2p-listen", n.settings.P2P}
}

func TestValidatorBinaryNetwork(t *testing.T) {
	binary := os.Getenv("QBTC_TEST_NODE_BINARY")
	if binary == "" {
		binary = buildNodeBinary(t)
	} else if !filepath.IsAbs(binary) {
		t.Fatal("QBTC_TEST_NODE_BINARY must be an absolute path")
	}
	manifest, manifestFile, nodes, entries := provisionBinaryValidators(t, binary, nil)
	verifier := NewVerifier(manifest)

	restarting := nodes[3]
	statePath := filepath.Join(restarting.home, "validator", "state.json")
	backup := statePath + ".saved"
	if err := os.Rename(statePath, backup); err != nil {
		t.Fatal(err)
	}
	rejectContext, rejectCancel := context.WithTimeout(t.Context(), 10*time.Second)
	result, err := exec.CommandContext(rejectContext, binary, binaryValidatorStartArgs(restarting)...).CombinedOutput()
	rejectCancel()
	if err == nil || !bytes.Contains(result, []byte("read validator signing state")) ||
		bytes.Contains(result, []byte("QBTC node started")) {
		t.Fatalf("validator accepted a missing signing state: %v\n%s", err, result)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("validator replaced its missing state: %v", err)
	}
	if err := os.Rename(backup, statePath); err != nil {
		t.Fatal(err)
	}

	for _, n := range nodes {
		n.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(n)...))
	}
	genesisTx := utxo.GenesisTxID(manifest.NetworkID())
	initialOutputs := make(map[utxo.Outpoint]utxo.Output)
	for index, output := range manifest.LedgerGenesis().Allocations {
		initialOutputs[utxo.Outpoint{TxID: genesisTx, Index: uint32(index)}] = output
	}
	var initialAppHash utxo.Hash
	for i, n := range nodes {
		waitHeight(t, n, 4)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		startup := replayThrough(t, ctx, n, manifest, 1)
		status, err := n.client.Status(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if status.NodeInfo.Network != manifest.ChainID() || status.ValidatorInfo.VotingPower != 1 ||
			!bytes.Equal(status.ValidatorInfo.Address, signerAddress(t, manifest, entries[i])) {
			t.Fatalf("validator %d started with unexpected network identity or voting power", i+1)
		}
		if startup.Height != 1 || startup.TransactionCount != 0 || startup.GenesisSupply != manifest.Supply() ||
			startup.BurnedFees != (utxo.Amount{}) || !maps.Equal(startup.UTXOs, initialOutputs) {
			t.Fatalf("validator %d does not agree with the initial allocations and supply", i+1)
		}
		if i == 0 {
			initialAppHash = startup.AppHash
		}
		if startup.AppHash != initialAppHash {
			t.Fatalf("validator %d reports a different height-1 AppHash", i+1)
		}
		checkState(t, waitState(t, n, 1), startup)
	}
	t.Logf("four equal-power validators on %s agree at height 1: AppHash %x, supply %s atomic units",
		manifest.ChainID(), initialAppHash, manifest.Supply())
	peer := nodes[0]

	raw, _, _, change := signedDevnetTransfer(t, manifest, testQBTC(t, 10))
	height, txID, first := confirmTransfer(t, peer, manifest, verifier, raw)
	observer := newObserver(t, manifest, peer)
	observer.startCommand(t, exec.Command(binary, "start", "--home", observer.home, "--peers", observer.settings.Peers,
		"--rpc-listen", observer.settings.RPC, "--p2p-listen", observer.settings.P2P))
	verifyAnchor(t, observer, verifier, first)
	_, firstResults := committedTransfer(t, observer, raw, first)
	firstHash, err := ResultCommitment(1, firstResults)
	if err != nil {
		t.Fatal(err)
	}
	verifyObserverCommand(t, binary, observer, manifestFile, raw, first, firstHash)
	checkObserver(t, observer, manifest, first, testQBTC(t, 1))

	waitHeight(t, restarting, height+1)
	restarting.stop(t)
	stateBlob, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var priorState privval.FilePVLastSignState
	if err := cmtjson.Unmarshal(stateBlob, &priorState); err != nil || priorState.Height < 1 || len(priorState.Signature) == 0 {
		t.Fatalf("validator did not retain a real signing position on shutdown: %v", err)
	}

	nextRaw := signDevnetChangeSpend(t, manifest, utxo.Outpoint{TxID: txID, Index: 1}, change)
	nextHeight, _, second := confirmTransfer(t, peer, manifest, verifier, nextRaw)
	restarting.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(restarting)...))
	verifyAnchor(t, restarting, verifier, second)
	address := signerAddress(t, manifest, entries[3])
	rejoinedHeight := waitForValidatorVote(t, peer, verifier, address, max(nextHeight+1, priorState.Height+1))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	status, err := restarting.client.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.NodeInfo.ID() != restarting.nodeID || status.ValidatorInfo.VotingPower != 1 ||
		!bytes.Equal(status.ValidatorInfo.Address, address) {
		t.Fatal("restarted node did not retain its P2P and validator identities")
	}
	verifyAnchor(t, observer, verifier, second)
	_, secondResults := committedTransfer(t, observer, nextRaw, second)
	secondHash, err := ResultCommitment(1, secondResults)
	if err != nil {
		t.Fatal(err)
	}
	checkObserver(t, observer, manifest, second, testQBTC(t, 2))
	verifyObserverCommand(t, binary, observer, manifestFile, nextRaw, second, secondHash)
	t.Logf("validator retained signing height %d and contributed an authenticated vote at height %d after restart",
		priorState.Height, rejoinedHeight)
}

func provisionBinaryValidators(t *testing.T, binary string, allocations []binaryAllocation) (*genesis.Manifest, string, []*localNode, []binaryValidatorEntry) {
	t.Helper()
	root := t.TempDir()
	var reserved []net.Listener
	defer func() {
		for _, listener := range reserved {
			listener.Close()
		}
	}()
	reserve := func() string {
		t.Helper()
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		reserved = append(reserved, listener)
		return listener.Addr().String()
	}

	nodes := make([]*localNode, 4)
	entries := make([]binaryValidatorEntry, len(nodes))
	for i := range nodes {
		home := filepath.Join(root, fmt.Sprintf("validator-%d", i+1))
		command := exec.CommandContext(t.Context(), binary, "validator-init", "--home", home)
		raw, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("provision validator %d: %v\n%s", i+1, err, raw)
		}
		var public struct {
			ID        p2p.ID               `json:"node_id"`
			Validator binaryValidatorEntry `json:"validator"`
		}
		if err := json.Unmarshal(raw, &public); err != nil || public.ID == "" || public.Validator.Power != 1 {
			t.Fatalf("invalid provisioned public validator identity: %v", err)
		}
		setup := settings{RPC: reserve(), P2P: reserve()}
		client, err := rpc.New("http://"+setup.RPC, "/websocket")
		if err != nil {
			t.Fatal(err)
		}
		n := &localNode{home: home, settings: setup, nodeID: public.ID, client: client}
		nodes[i], entries[i] = n, public.Validator
		t.Cleanup(func() { n.stop(t) })
	}
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b binaryValidatorEntry) int { return strings.Compare(a.PublicKey, b.PublicKey) })
	raw, err := os.ReadFile("../genesis/testdata/devnet-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	var source map[string]json.RawMessage
	if err := json.Unmarshal(raw, &source); err != nil {
		t.Fatal(err)
	}
	source["validators"], err = json.Marshal(sorted)
	if err != nil {
		t.Fatal(err)
	}
	if allocations != nil {
		source["allocations"], err = json.Marshal(allocations)
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err = json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := genesis.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	manifestFile := filepath.Join(root, "manifest.json")
	if err := os.WriteFile(manifestFile, manifest.CanonicalJSON(), 0600); err != nil {
		t.Fatal(err)
	}
	engineGenesis, err := exec.CommandContext(t.Context(), binary, "genesis", "--manifest", manifestFile).CombinedOutput()
	if err != nil {
		t.Fatalf("generate shared engine genesis: %v\n%s", err, engineGenesis)
	}
	for _, n := range nodes {
		var peers []string
		for _, peer := range nodes {
			if n != peer {
				peers = append(peers, string(peer.nodeID)+"@"+peer.settings.P2P)
			}
		}
		n.settings.Peers = strings.Join(peers, ",")
		if err := os.WriteFile(filepath.Join(n.home, "config", "genesis.json"), engineGenesis, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return manifest, manifestFile, nodes, entries
}

func signerAddress(t *testing.T, manifest *genesis.Manifest, entry binaryValidatorEntry) []byte {
	t.Helper()
	for _, member := range manifest.CometGenesis().Validators {
		if hex.EncodeToString(member.PubKey.Bytes()) == entry.PublicKey {
			return member.Address
		}
	}
	t.Fatal("provisioned validator absent from common genesis")
	return nil
}

func waitForValidatorVote(t *testing.T, node *localNode, verifier *Verifier, address []byte, first int64) int64 {
	t.Helper()
	cursor := voteCursor{next: first}
	progress := func() string {
		msg := fmt.Sprintf("no authenticated block vote by %X in canonical heights [%d,%d)", address, first, cursor.next)
		if cursor.seenOnly {
			msg += fmt.Sprintf(", only a local quorum seen at height %d", cursor.next)
		}
		return msg
	}
	wait(t, node, "restarted validator commit vote", 40*time.Second, func(ctx context.Context) error {
		status, err := node.client.Status(ctx)
		if err != nil {
			return fmt.Errorf("%s: status: %w", progress(), err)
		}
		found, err := cursor.scan(t, status.SyncInfo.LatestBlockHeight, verifier, address, func(height int64) (*ctypes.ResultCommit, error) {
			return node.client.Commit(ctx, &height)
		})
		if err != nil {
			return fmt.Errorf("%s: %w", progress(), err)
		}
		if found {
			return nil
		}
		return fmt.Errorf("%s, peer tip %d", progress(), status.SyncInfo.LatestBlockHeight)
	})
	return cursor.next
}
