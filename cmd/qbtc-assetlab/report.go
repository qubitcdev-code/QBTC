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
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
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

func reportCommand(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("report", flag.ContinueOnError)
	opt := flags.Bool("experimental", false, "enable disposable QAL1 network")
	path := flags.String("genesis", "", "trusted QAL1 engine genesis")
	var network labNetwork
	network.register(flags)
	endpoint := flags.String("rpc", "", "local HTTP RPC endpoint")
	height := flags.Int64("height", 0, "execution height with a signed successor")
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
	m, err := assetlab.ParseEngineGenesis(raw)
	if err != nil {
		return err
	}
	report, err := assetlab.Replay(ctx, client, m, *height)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}
