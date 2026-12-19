package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"

	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func inspectSnapshotCommand(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("inspect-snapshot", flag.ContinueOnError)
	var opt bool
	flags.BoolFunc("experimental", "enable offline QNR2 inspection", func(v string) error {
		if opt || v != "true" {
			return errors.New("specify --experimental once")
		}
		opt = true
		return nil
	})
	var manifest, file, manifestDigest, snapshotDigest string
	path := func(dst *string) func(string) error {
		return func(value string) error {
			if *dst != "" || value == "" {
				return errors.New("specify one nonempty input path")
			}
			*dst = value
			return nil
		}
	}
	flags.Func("manifest", "public binary genesis manifest", path(&manifest))
	flags.Func("file", "portable snapshot file", path(&file))
	pinOption(flags, "manifest-pin", "trusted manifest SHA-256", &manifestDigest)
	pinOption(flags, "snapshot-pin", "trusted snapshot SHA-256", &snapshotDigest)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !opt || flags.NArg() != 0 || manifest == "" || file == "" || manifestDigest == "" || snapshotDigest == "" {
		return errors.New("requires --experimental, --manifest, --manifest-pin, --file and --snapshot-pin")
	}
	mp, err := parsePin(manifestDigest)
	if err != nil {
		return err
	}
	sp, err := parsePin(snapshotDigest)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := qledger.InspectSnapshot(manifest, file, mp, sp)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(r)
}
