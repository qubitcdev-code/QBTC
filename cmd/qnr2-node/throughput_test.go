package main

import (
	"context"
	"flag"
	"strings"
	"testing"
	"time"
)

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
