package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const usage = "Usage\n  qbtc-node genesis --manifest PATH\n"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := io.WriteString(stdout, usage)
		return err
	}
	if len(args) == 0 || args[0] != "genesis" {
		return errors.New("expected the genesis command (see qbtc-node --help)")
	}
	flags := flag.NewFlagSet("genesis", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("manifest", "", "path to the QBTC genesis manifest")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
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
