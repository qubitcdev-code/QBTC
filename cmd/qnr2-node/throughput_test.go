package main

import (
	"context"
	"flag"
	"reflect"
	"strings"
	"testing"
	"time"

	cfg "github.com/cometbft/cometbft/config"
)

func TestThroughputIdleGossip(t *testing.T) {
	for _, profile := range []labNetwork{{}, {soak: true}, {throughput: true}} {
		expected := cfg.DefaultConfig()
		if profile.soak {
			expected.Consensus.TimeoutCommit = 5 * time.Second
		} else if profile.throughput {
			expected.Consensus.TimeoutCommit = 250 * time.Millisecond
			expected.Consensus.PeerGossipSleepDuration = 20 * time.Millisecond
		}
		for i := 0; i <= validators; i++ {
			actual := profile.configuration("", identity{Index: i})
			if !reflect.DeepEqual(expected.Consensus, actual.Consensus) ||
				!reflect.DeepEqual(expected.Mempool, actual.Mempool) ||
				expected.P2P.SendRate != actual.P2P.SendRate || expected.P2P.RecvRate != actual.P2P.RecvRate {
				t.Fatalf("unexpected timing or mempool settings for node %d, profile %+v", i, profile)
			}
		}
	}
}

func TestThroughputTimeout(t *testing.T) {
	var lab labNetwork
	flags := flag.NewFlagSet("start", flag.ContinueOnError)
	lab.register(flags)
	if lab.configuration("", identity{}).Consensus.TimeoutCommit != time.Second {
		t.Fatal("changed default timeout")
	}
	if err := flags.Parse([]string{"--throughput"}); err != nil {
		t.Fatal(err)
	}
	if lab.configuration("", identity{}).Consensus.TimeoutCommit != 250*time.Millisecond || lab.fair || lab.soak {
		t.Fatal("incorrect throughput settings")
	}
	err := run(context.Background(), []string{"start", "--experimental", "--soak", "--throughput"})
	if err == nil || !strings.Contains(err.Error(), "--throughput") {
		t.Fatalf("conflicting profiles: %v", err)
	}
}
