//go:build devnet_integration

package devnet

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cometbft/cometbft/types"
)

func TestCommitMetricsBinary(t *testing.T) {
	binary := os.Getenv("QBTC_TEST_NODE_BINARY")
	if binary == "" {
		binary = buildNodeBinary(t)
	} else if !filepath.IsAbs(binary) {
		t.Fatal("QBTC_TEST_NODE_BINARY must be an absolute path")
	}
	manifest, manifestPath, nodes, _ := provisionBinaryValidators(t, binary, nil)
	for _, n := range nodes {
		n.startCommand(t, exec.Command(binary, binaryValidatorStartArgs(n)...))
	}
	peer := nodes[0]
	height := int64(3)
	waitHeight(t, peer, height+1)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	commit, err := peer.client.Commit(ctx, &height)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewVerifier(manifest).VerifyCommit(height, &commit.SignedHeader); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+peer.settings.RPC+"/commit?height="+strconv.FormatInt(height, 10), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("capture commit: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatal(err)
	}

	var blockVotes, nilVotes, absentVotes int
	for _, signature := range commit.Commit.Signatures {
		switch signature.BlockIDFlag {
		case types.BlockIDFlagCommit:
			blockVotes++
		case types.BlockIDFlagNil:
			nilVotes++
		case types.BlockIDFlagAbsent:
			absentVotes++
		}
	}
	args := []string{"commit-metrics", "--manifest", manifestPath, "--samples", "5", "--height"}
	measure := exec.CommandContext(ctx, binary, append(args, strconv.FormatInt(height, 10))...)
	measure.Stdin = bytes.NewReader(raw)
	output, err := measure.CombinedOutput()
	if err != nil {
		t.Fatalf("measure saved commit: %v\n%s", err, output)
	}
	var report struct {
		ChainID     string `json:"chain_id"`
		NetworkID   string `json:"network_id"`
		Height      int64  `json:"height"`
		BlockHash   string `json:"block_hash"`
		CommitBytes int    `json:"commit_protobuf_bytes"`
		BlockVotes  int    `json:"block_votes"`
		NilVotes    int    `json:"nil_votes"`
		AbsentVotes int    `json:"absent_votes"`
		Samples     int    `json:"samples"`
		MedianNS    int64  `json:"median_ns"`
		P95NS       int64  `json:"p95_ns"`
	}
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, output)
	}
	networkID := manifest.NetworkID()
	if report.ChainID != manifest.ChainID() || report.NetworkID != hex.EncodeToString(networkID[:]) ||
		report.Height != height || report.BlockHash != hex.EncodeToString(commit.Commit.BlockID.Hash) ||
		report.CommitBytes != commit.Commit.ToProto().Size() || report.BlockVotes != blockVotes ||
		report.NilVotes != nilVotes || report.AbsentVotes != absentVotes || report.Samples != 5 ||
		report.MedianNS < 0 || report.P95NS < report.MedianNS {
		t.Fatalf("metrics do not match the authenticated commit: %s", output)
	}
	wrongHeight := exec.CommandContext(ctx, binary, append(args, strconv.FormatInt(height+1, 10))...)
	wrongHeight.Stdin = bytes.NewReader(raw)
	var stderr bytes.Buffer
	wrongHeight.Stderr = &stderr
	if output, err := wrongHeight.Output(); err == nil || len(output) != 0 ||
		!bytes.Contains(stderr.Bytes(), []byte("authenticate commit")) {
		t.Fatalf("wrong-height commit produced an unexpected result: %v\nstdout: %s\nstderr: %s", err, output, &stderr)
	}
	t.Logf("verified height %d block %s: %d protobuf bytes, %d block votes, median %.3f ms", height, report.BlockHash,
		report.CommitBytes, report.BlockVotes, float64(report.MedianNS)/float64(time.Millisecond))
}
