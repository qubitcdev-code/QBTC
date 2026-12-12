package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/qubitcdev-code/QBTC/genesis"
	"github.com/qubitcdev-code/QBTC/internal/commitmetrics"
)

const usage = `Usage
  qbtc-node version
  qbtc-node amount (--atomic UNITS | --qbtc AMOUNT)
  qbtc-node genesis --manifest PATH
  qbtc-node validator-init --home PATH
  qbtc-node start --home PATH --peers ID@HOST:PORT[,ID@HOST:PORT...] [--validator] [--rpc-listen IP:PORT] [--p2p-listen IP:PORT] [--allow-duplicate-ip] [--log-level LEVEL]
  qbtc-node wallet-init --wallet PATH
  qbtc-node balance --manifest PATH --owner-id OWNER_ID --height HEIGHT [--rpc URL]
  qbtc-node preview --manifest PATH --owner-id OWNER_ID --height HEIGHT --to OWNER_ID --amount UNITS --fee UNITS [--rpc URL]
  qbtc-node send --manifest PATH --wallet PATH --input TXID:INDEX [--input TXID:INDEX ...] --to OWNER_ID --amount UNITS --fee UNITS [--rpc URL] [--snapshot PATH]
  qbtc-node commit-metrics --manifest PATH --height HEIGHT [--samples COUNT] < commit.json
  qbtc-node verify-snapshot --manifest PATH --snapshot PATH [--rpc URL]
  qbtc-node explorer --manifest PATH --height HEIGHT --out FILE [--rpc URL]
  qbtc-node receipt --manifest PATH --tx-hash HASH [--height HEIGHT] [--rpc URL]
  qbtc-node verify --manifest PATH [--height HEIGHT] [--rpc URL] [--tx-hash HASH] [--owner-id OWNER_ID]
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := io.WriteString(stdout, usage)
		return err
	}
	if len(args) == 0 {
		return errors.New("expected a command (see qbtc-node --help)")
	}
	switch args[0] {
	case "version":
		return showVersion(args[1:], stdout)
	case "amount":
		return convertAmount(args[1:], stdout)
	case "genesis":
		return generateGenesis(args[1:], stdout)
	case "validator-init":
		return provisionValidator(args[1:], stdout)
	case "start":
		return startNode(ctx, args[1:], stdout, stderr)
	case "wallet-init":
		return provisionWallet(args[1:], stdout)
	case "balance":
		return walletBalance(ctx, args[1:], stdout)
	case "preview":
		return walletPreview(ctx, args[1:], stdout)
	case "send":
		return sendTransfer(ctx, args[1:], stdout)
	case "commit-metrics":
		return commitmetrics.Run("qbtc-node commit-metrics", args[1:], stdin, stdout)
	case "verify-snapshot":
		return verifySnapshot(ctx, args[1:], stdout)
	case "explorer":
		return exportExplorer(ctx, args[1:], stdout)
	case "verify", "receipt":
		return verifyHistory(ctx, args[0], args[1:], stdout)
	default:
		return fmt.Errorf("unknown command %q (see qbtc-node --help)", args[0])
	}
}

func generateGenesis(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("genesis", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("manifest", "", "path to the QBTC genesis manifest")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("expected a manifest path in qbtc-node genesis --manifest PATH")
	}

	raw, err := os.ReadFile(*path)
	if err != nil {
		return fmt.Errorf("read QBTC genesis manifest: %w", err)
	}
	manifest, err := genesis.Parse(raw)
	if err != nil {
		return fmt.Errorf("validate QBTC genesis manifest: %w", err)
	}
	encoded, err := cmtjson.MarshalIndent(manifest.CometGenesis(), "", "  ")
	if err != nil {
		return fmt.Errorf("encode CometBFT genesis: %w", err)
	}
	if _, err := stdout.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("write CometBFT genesis: %w", err)
	}
	return nil
}
