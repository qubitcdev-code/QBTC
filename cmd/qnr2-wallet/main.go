// Command qnr2-wallet verifies QNR2 wallet requests for a disposable local network.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, input io.Reader, output io.Writer) (err error) {
	f := flag.NewFlagSet("qnr2-wallet", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	opt := f.Bool("experimental", false, "enable the disposable local wallet")
	rpc := f.String("rpc", "", "observer IPv4 address and port")
	manifest := f.String("manifest", "", "binary QNR2 manifest")
	pin := f.String("pin", "", "trusted SHA-256 of the manifest")
	state := f.String("state", "", "private checkpoint directory")
	init := f.Bool("init", false, "create a new checkpoint directory")
	var source snapshotSource
	f.BoolVar(&source.follow, "follow", false, "enable live owner discovery from a pinned local snapshot")
	f.Func("resume-blocks", "restore the saved live index before listening (1 to 512 blocks)", func(s string) error {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 || n > maxResumeBlocks || strconv.FormatInt(n, 10) != s || source.resumeBlocks != 0 {
			return errors.New("expected one decimal startup budget from 1 to 512")
		}
		source.resumeBlocks = n
		return nil
	})
	once := func(dst *string) func(string) error {
		return func(value string) error {
			if *dst != "" || value == "" {
				return errors.New("expected one nonempty snapshot option")
			}
			*dst = value
			return nil
		}
	}
	f.Func("snapshot", "local QNR2 application snapshot for historical discovery", once(&source.path))
	f.Func("snapshot-pin", "trusted SHA-256 of the snapshot", once(&source.pin))
	var listen string
	f.Func("listen", "serve HTTP on this loopback IPv4 address and port", func(s string) error {
		if listen != "" || !loopback(s) {
			return errors.New("expected one loopback IPv4 address and nonzero port")
		}
		listen = s
		return nil
	})
	err = f.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		f.SetOutput(output)
		f.PrintDefaults()
		return nil
	}
	if err != nil || f.NArg() != 0 || !*opt || *rpc == "" || *manifest == "" || *pin == "" || *state == "" {
		return errors.New("usage: qnr2-wallet --experimental --rpc ADDRESS --manifest FILE --pin SHA256 --state DIR [--init] [--listen ADDRESS] [--snapshot FILE --snapshot-pin SHA256 [--follow [--resume-blocks N]]]")
	}
	if source.resumeBlocks != 0 && (listen == "" || *init || !source.follow || source.path == "" || source.pin == "") {
		return errors.New("--resume-blocks requires --listen, --follow, both snapshot options and existing state")
	}
	var req request
	if listen == "" {
		req, err = readRequest(input)
		if err != nil {
			return err
		}
	}
	// Leave normal interrupt handling in place while waiting for EOF on stdin.
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	w, err := openWallet(*rpc, *manifest, *pin, *state, *init, source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, w.Close()) }()
	if source.resumeBlocks != 0 {
		if err := w.resumeIndex(ctx, source.resumeBlocks); err != nil {
			return fmt.Errorf("resume saved owner index: %w", err)
		}
	}
	g := newGateway(listen, w.execute)
	if listen != "" {
		return serve(ctx, g)
	}
	result, err := g.invoke(ctx, req)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(result)
}

func serve(ctx context.Context, g *gateway) error {
	if !loopback(g.host) {
		return errors.New("expected a loopback IPv4 listener")
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp4", g.host)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:                      g,
		BaseContext:                  func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout:            5 * time.Second,
		ReadTimeout:                  10 * time.Second,
		WriteTimeout:                 queryTimeout + 15*time.Second,
		IdleTimeout:                  30 * time.Second,
		MaxHeaderBytes:               8192,
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     log.New(io.Discard, "", 0),
	}
	// Stop accepting connections on cancellation. Drain all active calls
	// before run releases the wallet's exclusive checkpoint lock.
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	err = server.Serve(listener)
	if ctx.Err() != nil && errors.Is(err, net.ErrClosed) {
		err = nil
	}
	return errors.Join(err, server.Shutdown(context.Background()))
}
