// qbtc-commit-metrics measures a commit captured during a testnet rehearsal.
package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/devnet"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const maxResponseBytes = 1 << 20

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, input io.Reader, output io.Writer) error {
	flags := flag.NewFlagSet("qbtc-commit-metrics", flag.ContinueOnError)
	flags.SetOutput(output)
	path := flags.String("manifest", "", "trusted QBTC manifest")
	height := flags.Int64("height", 0, "expected commit height")
	count := flags.Int("samples", 100, "repetitions of full commit verification")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if *path == "" || *height < 1 || *count < 1 || *count > 10000 || flags.NArg() != 0 {
		return errors.New("provide --manifest PATH, a positive --height, and 1 to 10000 samples")
	}

	rawManifest, err := os.ReadFile(*path)
	if err != nil {
		return fmt.Errorf("read trusted manifest: %w", err)
	}
	manifest, err := genesis.Parse(rawManifest)
	if err != nil {
		return fmt.Errorf("parse trusted manifest: %w", err)
	}
	response, err := io.ReadAll(io.LimitReader(input, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read commit response: %w", err)
	}
	if len(response) > maxResponseBytes {
		return errors.New("commit response exceeds 1 MiB")
	}
	var rawEnvelope struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(response, &rawEnvelope); err != nil {
		return fmt.Errorf("decode RPC envelope: %w", err)
	}
	if len(rawEnvelope.Result) == 0 || (len(rawEnvelope.Error) != 0 && string(rawEnvelope.Error) != "null") {
		return errors.New("expected a successful commit RPC response")
	}
	var result *ctypes.ResultCommit
	if err := cmtjson.Unmarshal(rawEnvelope.Result, &result); err != nil || result == nil {
		return errors.New("invalid commit RPC result")
	}

	signed := &result.SignedHeader
	verifier := devnet.NewVerifier(manifest)
	if err := verifier.VerifyCommit(*height, signed); err != nil {
		return fmt.Errorf("authenticate commit: %w", err)
	}
	durations := make([]int64, *count)
	for i := range durations {
		start := time.Now()
		err := verifier.VerifyCommit(*height, signed)
		durations[i] = time.Since(start).Nanoseconds()
		if err != nil {
			return fmt.Errorf("verify commit sample %d: %w", i+1, err)
		}
	}
	slices.Sort(durations)
	var blockVotes, nilVotes, absentVotes int
	for _, signature := range signed.Commit.Signatures {
		switch signature.BlockIDFlag {
		case types.BlockIDFlagCommit:
			blockVotes++
		case types.BlockIDFlagNil:
			nilVotes++
		case types.BlockIDFlagAbsent:
			absentVotes++
		}
	}
	network := manifest.NetworkID()
	return json.NewEncoder(output).Encode(struct {
		ChainID      string `json:"chain_id"`
		NetworkID    string `json:"network_id"`
		Height       int64  `json:"height"`
		BlockHash    string `json:"block_hash"`
		CommitBytes  int    `json:"commit_protobuf_bytes"`
		BlockVotes   int    `json:"block_votes"`
		NilVotes     int    `json:"nil_votes"`
		AbsentVotes  int    `json:"absent_votes"`
		Samples      int    `json:"samples"`
		MinimumNS    int64  `json:"minimum_ns"`
		MedianNS     int64  `json:"median_ns"`
		Percentile95 int64  `json:"p95_ns"`
		MaximumNS    int64  `json:"maximum_ns"`
		GoVersion    string `json:"go_version"`
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	}{
		ChainID: manifest.ChainID(), NetworkID: hex.EncodeToString(network[:]), Height: *height,
		BlockHash: hex.EncodeToString(signed.Commit.BlockID.Hash), CommitBytes: signed.Commit.ToProto().Size(),
		BlockVotes: blockVotes, NilVotes: nilVotes, AbsentVotes: absentVotes,
		Samples: *count, MinimumNS: durations[0], MedianNS: durations[(*count-1)/2],
		Percentile95: durations[(*count*95+99)/100-1], MaximumNS: durations[*count-1],
		GoVersion: runtime.Version(), OS: runtime.GOOS, Architecture: runtime.GOARCH,
	})
}
