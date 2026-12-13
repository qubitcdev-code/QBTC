// Command qbtc-assetlab runs a disposable QAL1 network on loopback or a private Docker bridge.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	ed "github.com/cometbft/cometbft/crypto/ed25519"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/proxy"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
)

// Set at build time for Docker evidence. This identifier is not an attestation.
var revision = "development"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "revision":
			if len(args) != 2 || args[1] != "--experimental" {
				return errors.New("revision requires --experimental")
			}
			_, err := fmt.Fprintln(os.Stdout, revision)
			return err
		case "report":
			return reportCommand(ctx, args[1:], os.Stdout)
		case "wallet-init":
			return walletInit(args[1:], os.Stdout)
		case "issue", "transfer":
			return paymentCommand(ctx, args[0], args[1:], os.Stdout)
		}
	}
	if len(args) == 0 || (args[0] != "init" && args[0] != "start") {
		return errors.New("usage: qbtc-assetlab init|start|report|wallet-init|issue|transfer|revision --experimental [options]")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	opt := flags.Bool("experimental", false, "enable disposable QAL1 network")
	var network labNetwork
	var root, owner, home string
	var port int
	if args[0] == "init" {
		flags.StringVar(&root, "root", "", "new network directory")
		flags.StringVar(&owner, "owner", "", "one or two comma-separated lowercase hex allocation owners")
		flags.IntVar(&port, "port-base", 28656, "first of ten consecutive node ports")
	} else {
		network.register(flags)
		flags.StringVar(&home, "home", "", "provisioned node directory")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if !*opt || flags.NArg() != 0 {
		return errors.New("requires --experimental and named options only")
	}
	if args[0] == "init" {
		chain, err := initialize(root, owner, port)
		if err == nil {
			fmt.Println(chain)
		}
		return err
	}
	if home == "" {
		return errors.New("start requires --home")
	}
	return network.start(ctx, filepath.Clean(home))
}

func privateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("expected private node directory")
	}
	return nil
}

func readRecord(path string, out any) error {
	raw, err := cometnode.ReadPrivateFile(path)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw, out); err != nil {
		return err
	}
	canonical, err := json.Marshal(out)
	if err != nil || !bytes.Equal(raw, canonical) {
		return errors.New("invalid QAL1 home record")
	}
	return nil
}

func (network labNetwork) configuration(home string, id identity) *cfg.Config {
	cfg := cfg.DefaultConfig().SetRoot(home)
	cfg.Moniker = fmt.Sprintf("qal1-%d", id.Index)
	port := id.Port + 2*id.Index
	host := network.host(id.Index)
	cfg.RPC.ListenAddress = fmt.Sprintf("tcp://%s:%d", host, port+1)
	cfg.P2P.ListenAddress = fmt.Sprintf("tcp://%s:%d", host, port)
	var peers []string
	for i, peer := range id.Peers {
		if i != id.Index {
			peers = append(peers, fmt.Sprintf("%s@%s:%d", peer, network.host(i), id.Port+2*i))
		}
	}
	cfg.P2P.PersistentPeers = strings.Join(peers, ",")
	cfg.P2P.AllowDuplicateIP = !network.subnet.IsValid()
	cfg.P2P.PexReactor = false
	cfg.StateSync.Enable = false
	cfg.Storage.DiscardABCIResponses = false
	return cfg
}

func (network labNetwork) start(ctx context.Context, home string) error {
	return network.runNode(ctx, home, func(app *assetlab.Application) (abci.Application, cfg.DBProvider) {
		return app, cometnode.OpenDB
	})
}

func (network labNetwork) runNode(ctx context.Context, home string, wrap func(*assetlab.Application) (abci.Application, cfg.DBProvider)) error {
	for _, path := range []string{home, filepath.Join(home, "config"), filepath.Join(home, "data")} {
		if err := privateDir(path); err != nil {
			return err
		}
	}
	var id identity
	if err := readRecord(filepath.Join(home, "qal1.json"), &id); err != nil {
		return err
	}
	if !id.valid() {
		return errors.New("invalid experimental node identity")
	}
	config := network.configuration(home, id)
	if err := config.ValidateBasic(); err != nil {
		return err
	}
	raw, err := cometnode.ReadPrivateFile(config.GenesisFile())
	if err != nil {
		return err
	}
	m, err := assetlab.ParseEngineGenesis(raw)
	if err != nil {
		return err
	}
	if id.Chain != m.ChainID() {
		return errors.New("unexpected QAL1 network")
	}
	doc := m.CometGenesis()
	if err = cometnode.CheckExactStoredGenesis(config.DBDir(), doc); err != nil {
		return err
	}
	path := filepath.Join(config.DBDir(), "qal1.db")
	if _, err = os.Lstat(path); err != nil {
		return err
	}
	app, err := assetlab.OpenApplication(path, raw)
	if err != nil {
		return err
	}
	defer app.Close()
	data, err := cometnode.ReadPrivateFile(config.NodeKeyFile())
	if err != nil {
		return err
	}
	var peer p2p.NodeKey
	if cmtjson.Unmarshal(data, &peer) != nil {
		return errors.New("invalid QAL1 peer key")
	}
	private, ok := peer.PrivKey.(ed.PrivKey)
	if !ok || len(private) != ed25519.PrivateKeySize || !bytes.Equal(private, ed25519.NewKeyFromSeed(private[:32])) || string(peer.ID()) != id.Peers[id.Index] {
		return errors.New("wrong QAL1 peer identity")
	}
	signer, err := loadSigner(home, id, doc, peer.PubKey())
	if err != nil {
		return err
	}
	logger := log.NewFilter(log.NewTMLogger(log.NewSyncWriter(os.Stderr)), log.AllowError())
	application, dbProvider := wrap(app)
	instance, err := node.NewNodeWithContext(ctx, config, signer, &peer, proxy.NewLocalClientCreator(application),
		func() (*types.GenesisDoc, error) { return doc, nil }, dbProvider, node.DefaultMetricsProvider(config.Instrumentation), logger)
	if err != nil {
		return err
	}
	if instance.GenesisDoc().ChainID != doc.ChainID {
		return errors.New("stored network mismatch")
	}
	if err = instance.Start(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-app.Failed():
	}
	err = instance.Stop()
	instance.Wait()
	return errors.Join(err, app.Failure())
}
