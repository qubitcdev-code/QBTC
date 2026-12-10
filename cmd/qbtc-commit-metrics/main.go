// qbtc-commit-metrics measures a commit captured during a testnet rehearsal.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/qubitcdev-code/QBTC/internal/commitmetrics"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, input io.Reader, output io.Writer) error {
	return commitmetrics.Run("qbtc-commit-metrics", args, input, output)
}
