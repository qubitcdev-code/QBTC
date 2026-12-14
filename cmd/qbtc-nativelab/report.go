package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	rpc "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/qubitcdev-code/QBTC/internal/nativelab"
)

func (network labNetwork) localRPC(endpoint string) (*rpc.HTTP, error) {
	host, ok := strings.CutPrefix(endpoint, "http://")
	addr, err := netip.ParseAddrPort(host)
	if !ok || err != nil || !network.allows(addr.Addr()) || addr.Port() == 0 {
		return nil, errors.New("expected an allowed local HTTP RPC IP and nonzero port")
	}
	client := &http.Client{
		Transport:     &http.Transport{DisableCompression: true},
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("unexpected RPC redirect") },
	}
	return rpc.NewWithClient("http://"+addr.String(), "/websocket", client)
}

func reportCommand(ctx context.Context, command string, args []string, out io.Writer) error {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	opt := flags.Bool("experimental", false, "enable disposable QNR1 network")
	path := flags.String("genesis", "", "trusted QNR1 engine genesis")
	var network labNetwork
	network.register(flags)
	endpoint := flags.String("rpc", "", "local HTTP RPC endpoint")
	height := flags.Int64("height", 0, "execution height with a signed successor")
	var wallet, recipient string
	if command == "spend" {
		flags.StringVar(&wallet, "wallet", "", "private disposable wallet")
		flags.StringVar(&recipient, "to", "", "recipient owner ID")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !*opt || flags.NArg() != 0 || *path == "" || *height <= 0 {
		return errors.New("report requires --experimental --genesis PATH --rpc URL --height H")
	}
	client, err := network.localRPC(*endpoint)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	_, m, err := nativelab.ParseEngineGenesis(raw)
	if err != nil {
		return err
	}
	report, err := nativelab.Replay(ctx, client, m, *height)
	if err != nil {
		return err
	}
	if command == "spend" {
		return spend(ctx, client, m, report, wallet, recipient, out)
	}
	return json.NewEncoder(out).Encode(report)
}
