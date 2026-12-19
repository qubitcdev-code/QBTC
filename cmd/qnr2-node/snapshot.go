package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func parsePin(v string) (utxo.Hash, error) {
	var pin utxo.Hash
	if len(v) != hex.EncodedLen(len(pin)) {
		return pin, errors.New("expected SHA-256 pin")
	}
	if _, err := hex.Decode(pin[:], []byte(v)); err != nil || hex.EncodeToString(pin[:]) != v || pin == (utxo.Hash{}) {
		return utxo.Hash{}, errors.New("invalid lowercase SHA-256 pin")
	}
	return pin, nil
}

func (h *nodeHome) database(source string) (string, error) {
	if source == "" {
		return filepath.Join(h.config.DBDir(), "qnr2.db"), nil
	}
	if h.id.Retention != compactProfile {
		return "", errors.New("snapshot recovery requires a compact validator")
	}
	if _, err := parsePin(source); err != nil {
		return "", err
	}
	return filepath.Join(h.config.DBDir(), "qnr2-"+source+".db"), nil
}

func (h *nodeHome) openApplication(source string, fair bool) (*qledger.Application, error) {
	path, err := h.database(source)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("expected private QNR2 application file")
	}
	if source != "" {
		if fair {
			return nil, errors.New("snapshot recovery supports FIFO only")
		}
		pin, err := parsePin(source)
		if err != nil {
			return nil, err
		}
		return qledger.OpenSnapshotApplication(path, h.raw, pin)
	}
	if fair {
		return qledger.OpenFairApplication(path, h.raw)
	}
	return qledger.OpenApplication(path, h.raw)
}

type checkpointOptions struct {
	file, source, digest string
	height               int64
	paged                bool
}

func pagedOption(flags *flag.FlagSet, value *bool) {
	flags.BoolFunc("paged", "select version 3 with permanent ID pages", func(v string) error {
		if *value || v != "true" {
			return errors.New("specify --paged once to select version 3")
		}
		*value = true
		return nil
	})
}

func pinOption(flags *flag.FlagSet, name, usage string, value *string) {
	flags.Func(name, usage, func(text string) error {
		if *value != "" {
			return fmt.Errorf("specify --%s only once", name)
		}
		if _, err := parsePin(text); err != nil {
			return err
		}
		*value = text
		return nil
	})
}

func snapshotCommand(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	opt := flags.Bool("experimental", false, "enable disposable QNR2 network")
	home := flags.String("home", "", "stopped QNR2 home")
	var manifest string
	pinOption(flags, "manifest-pin", "trusted manifest SHA-256", &manifest)
	var opts checkpointOptions
	flags.Int64Var(&opts.height, "height", 0, "retained execution height with a signed successor")
	flags.StringVar(&opts.file, "file", "", "portable snapshot file")
	if args[0] == "restore" {
		pinOption(flags, "snapshot-pin", "trusted snapshot SHA-256", &opts.digest)
	} else {
		pagedOption(flags, &opts.paged)
		pinOption(flags, "source-pin", "previously restored application base SHA-256", &opts.source)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if !*opt || flags.NArg() != 0 || *home == "" || opts.height < 1 || opts.file == "" {
		return errors.New("requires --experimental, --home, --height, --file and named options only")
	}
	if args[0] == "restore" {
		if _, err := parsePin(opts.digest); err != nil {
			return err
		}
	}
	pin, err := parsePin(manifest)
	if err != nil {
		return err
	}
	h, err := (labNetwork{}).openHome(filepath.Clean(*home))
	if err != nil {
		return err
	}
	defer h.lock.Close()
	if pin != sha256.Sum256(h.manifest) {
		return errors.New("unexpected manifest pin")
	}
	report, err := h.checkpoint(ctx, opts)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(report)
}

// The monetary fields describe the local execution tip, which may differ
// from the historical execution height certified by the signed successor.
type snapshotReport struct {
	Chain         string    `json:"chain_id"`
	Height        int64     `json:"height"`
	Root          string    `json:"app_hash"`
	Results       string    `json:"results_hash"`
	SHA           string    `json:"sha256"`
	Bytes         int64     `json:"snapshot_bytes"`
	DatabaseBytes int64     `json:"database_bytes"`
	OpenMicros    int64     `json:"open_us"`
	Tip           int64     `json:"tip"`
	TipRoot       string    `json:"tip_app_hash"`
	Balances      string    `json:"tip_balances_sha256"`
	Live          string    `json:"tip_live_atoms"`
	Gross         string    `json:"tip_gross_atoms"`
	Burned        string    `json:"tip_burned_atoms"`
	Fees          [4]string `json:"tip_fees_atoms"`
	Redeemed      [4]string `json:"tip_redeemed_atoms"`
	Rewards       [4]string `json:"tip_rewards_atoms"`
}

func (r *snapshotReport) measure(a *qledger.Application, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	r.DatabaseBytes = info.Size()
	balances, err := a.Store().Balances()
	if err != nil {
		return err
	}
	atoms := make(map[string]string, len(balances))
	for owner, amount := range balances {
		atoms[hex.EncodeToString(owner[:])] = amount.String()
	}
	data, err := json.Marshal(atoms)
	if err != nil {
		return err
	}
	r.Balances = fmt.Sprintf("%x", sha256.Sum256(data))
	tip, root := a.Store().Tip()
	r.Tip = tip.Height()
	r.TipRoot = hex.EncodeToString(root[:])
	totals, counters := tip.Totals(), tip.Counters()
	r.Live = tip.Live().String()
	r.Gross = totals.Gross.String()
	r.Burned = totals.Burned.String()
	for i := range r.Fees {
		r.Fees[i] = counters.Fees[i].String()
		r.Redeemed[i] = counters.Redeemed[i].String()
		r.Rewards[i] = totals.Rewards[i].String()
	}
	return nil
}

func (h *nodeHome) checkpoint(ctx context.Context, opts checkpointOptions) (r snapshotReport, err error) {
	restore := opts.digest != ""
	dir := h.config.DBDir()
	path, err := h.database(opts.source)
	if err != nil {
		return r, err
	}
	var destination string
	var pin utxo.Hash
	if restore {
		destination, err = h.database(opts.digest)
		if err != nil {
			return r, err
		}
		if _, e := os.Lstat(destination); !os.IsNotExist(e) {
			return r, errors.New("snapshot destination must be new")
		}
		staging, e := os.MkdirTemp(dir, ".qnr2-restore-")
		if e != nil {
			return r, e
		}
		defer os.RemoveAll(staging)
		path = filepath.Join(staging, "candidate.db")
		pin, err = parsePin(opts.digest)
		if err != nil {
			return r, err
		}
		if err = qledger.RestoreSnapshot(path, h.raw, opts.file, pin); err != nil {
			return r, err
		}
	}
	open := func() (*qledger.Application, error) {
		if restore {
			return qledger.OpenSnapshotApplication(path, h.raw, pin)
		}
		return h.openApplication(opts.source, false)
	}
	// The engine reader opens only read-only stores and never loads a signer.
	begin := time.Now()
	a, err := open()
	if err != nil {
		return r, err
	}
	defer func() {
		if a != nil {
			err = errors.Join(err, a.Close())
		}
	}()
	r.OpenMicros = time.Since(begin).Microseconds()
	successor, err := h.verifyTail(ctx, a, opts.height, restore)
	if err != nil {
		return r, err
	}
	if restore {
		err = a.Close()
		a = nil
		if err != nil {
			return r, err
		}
		begin = time.Now()
		a, err = open()
		if err != nil {
			return r, err
		}
		r.OpenMicros = time.Since(begin).Microseconds()
	}
	if err = checkStartup(a, h.doc, dir); err != nil {
		return r, err
	}
	if err = r.measure(a, path); err != nil {
		return r, err
	}
	r.Height = opts.height
	r.Chain = h.doc.ChainID
	r.Root = hex.EncodeToString(successor.AppHash)
	r.Results = hex.EncodeToString(successor.LastResultsHash)
	if err = ctx.Err(); err != nil {
		return r, err
	}
	if !restore {
		export := a.ExportSnapshot
		if opts.paged {
			export = a.ExportPagedSnapshot
		}
		pin, err = export(opts.file, successor)
		if err != nil {
			return r, err
		}
	}
	if err = a.Close(); err != nil {
		a = nil
		return r, err
	}
	a = nil
	info, err := os.Lstat(opts.file)
	if err != nil {
		return r, err
	}
	r.SHA = hex.EncodeToString(pin[:])
	r.Bytes = info.Size()
	if restore {
		if err = ctx.Err(); err != nil {
			return r, err
		}
		// Publish only a closed, reopened and checked database on the same
		// filesystem. Link cannot replace another candidate or the source.
		if err = os.Link(path, destination); err != nil {
			return r, err
		}
		if err = cometnode.SyncDirectory(dir); err != nil {
			return r, err
		}
	}
	return r, nil
}
