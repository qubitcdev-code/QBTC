package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func parseLabNetwork(args ...string) (labNetwork, error) {
	var network labNetwork
	flags := flag.NewFlagSet("test", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	network.register(flags)
	err := flags.Parse(args)
	return network, err
}

func TestDockerSubnetValidation(t *testing.T) {
	for _, cidr := range []string{"10.0.0.0/24", "172.16.0.0/24", "172.31.255.0/24", "192.168.255.0/24"} {
		network, err := parseLabNetwork("--docker-subnet", cidr)
		if err != nil || network.subnet.String() != cidr {
			t.Fatalf("subnet %q: %v, error %v", cidr, network.subnet, err)
		}
	}
	for _, cidr := range []string{
		"", "10.1.2.0", "10.1.2.3/24", "10.1.2.0/23", "10.1.2.0/25", "172.15.255.0/24", "172.32.0.0/24",
		"192.169.0.0/24", "100.64.0.0/24", "127.0.0.0/24", "169.254.0.0/24", "0.0.0.0/24", "192.0.2.0/24",
		"fd00::/24", "::ffff:10.0.0.0/120", "10.01.2.0/24", " 10.1.2.0/24",
	} {
		if _, err := parseLabNetwork("--docker-subnet", cidr); err == nil {
			t.Fatalf("accepted subnet %q", cidr)
		}
	}
	if _, err := parseLabNetwork("--docker-subnet=10.1.2.0/24", "--docker-subnet=10.1.3.0/24"); err == nil {
		t.Fatal("accepted multiple Docker networks")
	}
}

func TestDockerConfiguration(t *testing.T) {
	docker, err := parseLabNetwork("--docker-subnet", "172.21.23.0/24")
	requireOK(t, err)
	local, err := parseLabNetwork()
	requireOK(t, err)
	id := identity{Port: 28656}
	for i := range id.Peers {
		id.Peers[i] = fmt.Sprintf("%040x", i+1)
	}
	for i := range id.Peers {
		id.Index = i
		for _, network := range []labNetwork{local, docker} {
			host := func(index int) string {
				if network == local {
					return "127.0.0.1"
				}
				return fmt.Sprintf("172.21.23.%d", 10+index)
			}
			config := network.configuration(t.TempDir(), id)
			requireOK(t, config.ValidateBasic())
			if config.P2P.ListenAddress != fmt.Sprintf("tcp://%s:%d", host(i), 28656+i*2) ||
				config.RPC.ListenAddress != fmt.Sprintf("tcp://%s:%d", host(i), 28657+i*2) ||
				config.P2P.AllowDuplicateIP != (network == local) || config.P2P.PexReactor {
				t.Fatalf("unexpected node %d configuration on %v", i, network)
			}
			var peers []string
			for j, peer := range id.Peers {
				if i != j {
					peers = append(peers, fmt.Sprintf("%s@%s:%d", peer, host(j), 28656+j*2))
				}
			}
			if config.P2P.PersistentPeers != strings.Join(peers, ",") {
				t.Fatalf("node %d peers: %s", i, config.P2P.PersistentPeers)
			}
			if _, err := network.localRPC(fmt.Sprintf("http://%s:%d", host(i), 28657+i*2)); err != nil {
				t.Fatalf("node %d rejected its RPC endpoint: %v", i, err)
			}
		}
	}
}

func TestDockerRPCScope(t *testing.T) {
	docker, err := parseLabNetwork("--docker-subnet", "172.21.23.0/24")
	requireOK(t, err)
	if _, err := (labNetwork{}).localRPC("http://172.21.23.10:28657"); err == nil {
		t.Fatal("accepted Docker address without opt-in")
	}
	for _, endpoint := range []string{
		"http://127.0.0.1:28657", "http://[::1]:28657", "http://172.21.24.10:28657", "http://172.21.23.9:28657",
		"http://172.21.23.15:28657", "http://[::ffff:172.21.23.10]:28657", "http://172.21.23.10:0",
		"http://172.21.23.10:65536", "https://172.21.23.10:28657", "http://validator:28657",
		"http://user@172.21.23.10:28657", "http://172.21.23.10:28657/path", "http://172.21.23.10:28657?x=1",
	} {
		if _, err := docker.localRPC(endpoint); err == nil {
			t.Fatalf("accepted RPC endpoint %q", endpoint)
		}
	}
}

func TestDockerFlagScope(t *testing.T) {
	const option = "--docker-subnet=172.21.23.0/24"
	missing := filepath.Join(t.TempDir(), "missing")
	for _, command := range []string{"start", "report", "issue", "transfer"} {
		args := []string{command, "--experimental", option}
		if command == "start" {
			args = append(args, "--home", missing)
		} else {
			args = append(args, "--genesis", missing, "--height", "1", "--rpc", "http://172.21.23.14:28665")
			if command != "report" {
				args = append(args, "--wallet", missing, "--fee", "1", "--quantity", "1")
			}
		}
		// A missing input file stops execution after option validation and before any network request.
		if err := run(t.Context(), args); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s rejected Docker options: %v", command, err)
		}
	}
	for _, command := range []string{"init", "wallet-init"} {
		if err := run(t.Context(), []string{command, "--experimental", option}); err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
			t.Fatalf("%s should not accept Docker settings: %v", command, err)
		}
	}
}
