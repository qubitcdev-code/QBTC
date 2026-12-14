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
	"path/filepath"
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
	var endpoint, archive string
	var at *int64
	if command != "verify" {
		network.register(flags)
		flags.StringVar(&endpoint, "rpc", "", "local HTTP RPC endpoint")
	} else {
		at = flags.Int64("at", 0, "report an earlier execution height after checking the entire archive")
	}
	if command != "spend" {
		flags.StringVar(&archive, "archive", "", "signed history output for report or required input for verify")
	}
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
		return errors.New("requires --experimental --genesis PATH --height H")
	}
	if command == "verify" && archive == "" {
		return errors.New("verify requires --archive")
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	_, m, err := nativelab.ParseEngineGenesis(raw)
	if err != nil {
		return err
	}
	if command == "verify" {
		f, err := os.Open(archive)
		if err != nil {
			return err
		}
		defer f.Close()
		target := *height
		flags.Visit(func(flag *flag.Flag) {
			if flag.Name == "at" {
				target = *at
			}
		})
		report, err := nativelab.OfflineAt(ctx, f, m, *height, target)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(report)
	}
	client, err := network.localRPC(endpoint)
	if err != nil {
		return err
	}
	var report *nativelab.Report
	if archive != "" {
		report, err = publishArchive(archive, func(w io.Writer) (*nativelab.Report, error) {
			return nativelab.Export(ctx, client, m, *height, w)
		})
	} else {
		report, err = nativelab.Replay(ctx, client, m, *height)
	}
	if err != nil {
		return err
	}
	if command == "spend" {
		return spend(ctx, client, m, report, wallet, recipient, out)
	}
	return json.NewEncoder(out).Encode(report)
}

// Link the completed file into place without replacing an existing archive.
func publishArchive(path string, write func(io.Writer) (*nativelab.Report, error)) (*nativelab.Report, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".qnr1-history-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	report, err := write(f)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if err = os.Link(f.Name(), path); err != nil {
		return nil, err
	}
	return report, nil
}
