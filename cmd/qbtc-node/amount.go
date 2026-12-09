package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"

	utxo "github.com/qubitcdev-code/QBTC"
)

func convertAmount(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("amount", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	atomic := flags.String("atomic", "", "amount in atomic units")
	coins := flags.String("qbtc", "", "amount in QBTC")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	supplied := make(map[string]bool, 2)
	flags.Visit(func(f *flag.Flag) { supplied[f.Name] = true })
	if flags.NArg() != 0 || supplied["atomic"] == supplied["qbtc"] {
		return errors.New("amount requires either --atomic UNITS or --qbtc AMOUNT")
	}
	var amount utxo.Amount
	var err error
	if supplied["atomic"] {
		amount, err = utxo.ParseAmount(*atomic)
	} else {
		amount, err = utxo.ParseQBTC(*coins)
	}
	if err != nil {
		return errors.New("invalid amount: use an exact decimal within the monetary bound and at most 18 fractional digits")
	}
	return json.NewEncoder(stdout).Encode(struct {
		AtomicUnits string `json:"atomic_units"`
		QBTC        string `json:"qbtc"`
	}{AtomicUnits: amount.String(), QBTC: amount.QBTCString()})
}
