package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"strconv"

	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func snapshotWindowCommand(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("snapshot-window", flag.ContinueOnError)
	var opt, paged bool
	pagedOption(flags, &paged)
	var dir, manifest, source string
	var height int64
	flags.BoolFunc("experimental", "enable offline QNR2 snapshot sizing", func(v string) error {
		if opt || v != "true" {
			return errors.New("specify --experimental once")
		}
		opt = true
		return nil
	})
	flags.Func("home", "stopped, synchronized QNR2 home", func(v string) error {
		if v == "" || dir != "" {
			return errors.New("specify one nonempty --home")
		}
		dir = v
		return nil
	})
	flags.Func("height", "first retained execution height", func(v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if height != 0 || err != nil || n < 1 || strconv.FormatInt(n, 10) != v {
			return errors.New("specify one positive decimal --height")
		}
		height = n
		return nil
	})
	pinOption(flags, "manifest-pin", "trusted manifest SHA-256", &manifest)
	pinOption(flags, "source-pin", "previously restored application base SHA-256", &source)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !opt || dir == "" || manifest == "" || height < 1 || flags.NArg() != 0 {
		return errors.New("requires --experimental, --home, --manifest-pin and --height")
	}
	pin, err := parsePin(manifest)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h, err := (labNetwork{}).openHome(filepath.Clean(dir))
	if err != nil {
		return err
	}
	defer h.lock.Close()
	if pin != sha256.Sum256(h.manifest) {
		return errors.New("unexpected manifest pin")
	}
	report, err := h.snapshotWindow(ctx, height, source, paged)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}

func (h *nodeHome) snapshotWindow(ctx context.Context, height int64, source string, paged bool) (w qledger.SnapshotWindow, err error) {
	a, err := h.openApplication(source, false)
	if err != nil {
		return w, err
	}
	defer func() { err = errors.Join(err, a.Close()) }()
	var successors []*types.SignedHeader
	_, err = h.checkTail(ctx, a, height, false, func(s *types.SignedHeader) {
		successors = append(successors, s)
	})
	if err != nil {
		return w, err
	}
	if err = checkStartup(a, h.doc, h.config.DBDir()); err != nil {
		return w, err
	}
	if paged {
		return a.PagedSnapshotWindow(ctx, successors)
	}
	return a.SnapshotWindow(ctx, successors)
}
