package main

import (
	"flag"
	"testing"
	"time"
)

func TestSoakTimeout(t *testing.T) {
	var lab labNetwork
	flags := flag.NewFlagSet("start", flag.ContinueOnError)
	lab.register(flags)
	if lab.configuration("", identity{}).Consensus.TimeoutCommit != time.Second {
		t.Fatal("default timeout changed")
	}
	if err := flags.Parse([]string{"--soak"}); err != nil {
		t.Fatal(err)
	}
	if lab.configuration("", identity{}).Consensus.TimeoutCommit != 5*time.Second || lab.fair {
		t.Fatal("wrong endurance profile")
	}
}
