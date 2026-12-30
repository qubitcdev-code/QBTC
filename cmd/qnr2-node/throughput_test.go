package main

import (
	"context"
	"flag"
	"net/netip"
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
			expected.Consensus.PeerGossipSleepDuration = 5 * time.Millisecond
			expected.P2P.FlushThrottleTimeout = 4 * time.Millisecond
		}
		for _, subnet := range []netip.Prefix{{}, netip.MustParsePrefix("172.28.0.0/24")} {
			profile.subnet = subnet
			for i := 0; i <= validators; i++ {
				id := identity{Index: i, Port: 26656}
				if subnet.IsValid() && i < validators {
					id.Retention = compactProfile
				}
				actual := profile.configuration("", id)
				if !reflect.DeepEqual(expected.Consensus, actual.Consensus) ||
					!reflect.DeepEqual(expected.Mempool, actual.Mempool) ||
					expected.P2P.FlushThrottleTimeout != actual.P2P.FlushThrottleTimeout ||
					expected.P2P.MaxPacketMsgPayloadSize != actual.P2P.MaxPacketMsgPayloadSize ||
					expected.P2P.SendRate != actual.P2P.SendRate || expected.P2P.RecvRate != actual.P2P.RecvRate {
					t.Fatalf("unexpected settings for node %d (subnet %v, soak %t, throughput %t): commit %v, gossip %v, flush %v",
						i, subnet, profile.soak, profile.throughput, actual.Consensus.TimeoutCommit,
						actual.Consensus.PeerGossipSleepDuration, actual.P2P.FlushThrottleTimeout)
				}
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
	actual := lab.configuration("", identity{})
	if actual.Consensus.TimeoutCommit != 250*time.Millisecond || lab.fair || lab.soak ||
		actual.Consensus.PeerGossipSleepDuration != 5*time.Millisecond || actual.P2P.FlushThrottleTimeout != 4*time.Millisecond {
		t.Fatal("incorrect throughput settings")
	}
	err := run(context.Background(), []string{"start", "--experimental", "--soak", "--throughput"})
	if err == nil || !strings.Contains(err.Error(), "--throughput") {
		t.Fatalf("conflicting profiles: %v", err)
	}
}
