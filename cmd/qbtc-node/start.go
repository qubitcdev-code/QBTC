package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/crypto"
	cometed "github.com/cometbft/cometbft/crypto/ed25519"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/proxy"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/abciapp"
	"github.com/qubitcdev-code/QBTC/genesis"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
)

type observerIdentity struct {
	publicKey crypto.PubKey
}

func (id observerIdentity) GetPubKey() (crypto.PubKey, error) { return id.publicKey, nil }

func (observerIdentity) SignVote(string, *cmtproto.Vote) error {
	return errors.New("observer nodes cannot sign consensus votes")
}

func (observerIdentity) SignProposal(string, *cmtproto.Proposal) error {
	return errors.New("observer nodes cannot sign consensus proposals")
}

func startNode(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("start", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	home := flags.String("home", "", "node home")
	peers := flags.String("peers", "", "comma-separated persistent P2P peers")
	rpcListen := flags.String("rpc-listen", "127.0.0.1:26657", "RPC IP address and port")
	p2pListen := flags.String("p2p-listen", "0.0.0.0:26656", "P2P IP address and port")
	validatorMode := flags.Bool("validator", false, "enable the provisioned consensus signer")
	allowDuplicateIP := flags.Bool("allow-duplicate-ip", false, "allow peers sharing an IP address during local rehearsals")
	logLevel := flags.String("log-level", "info", "log level (debug, info, warn, error, or none)")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *home == "" || *peers == "" || flags.NArg() != 0 {
		return errors.New("start requires --home PATH and --peers ID@HOST:PORT[,ID@HOST:PORT...]")
	}
	filter, err := log.AllowLevel(*logLevel)
	if err != nil {
		return fmt.Errorf("invalid --log-level: %w", err)
	}
	config, err := nodeConfig(*home, *peers, *rpcListen, *p2pListen)
	if err != nil {
		return err
	}
	config.P2P.AllowDuplicateIP = *allowDuplicateIP
	raw, err := os.ReadFile(config.GenesisFile())
	if err != nil {
		return fmt.Errorf("read node genesis: %w", err)
	}
	_, doc, err := genesis.ParseCometGenesis(raw)
	if err != nil {
		return fmt.Errorf("validate node genesis: %w", err)
	}
	if err := cometnode.CheckStoredGenesis(config.DBDir(), doc); err != nil {
		return fmt.Errorf("validate stored consensus genesis: %w", err)
	}
	logger := log.NewFilter(log.NewTMLogger(log.NewSyncWriter(stderr)), filter)
	if delay := time.Until(doc.GenesisTime); delay > 0 {
		logger.Info("Waiting for testnet genesis time", "time", doc.GenesisTime)
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := os.MkdirAll(config.DBDir(), 0700); err != nil {
		return fmt.Errorf("create node data directory: %w", err)
	}
	app, err := abciapp.Open(filepath.Join(config.DBDir(), "utxo.db"), raw)
	if err != nil {
		return fmt.Errorf("open node ledger: %w", err)
	}
	defer app.Close()

	// The open ledger locks this node home while its identity is loaded or created.
	key, err := loadNodeKey(config.NodeKeyFile())
	if err != nil {
		return fmt.Errorf("prepare P2P identity: %w", err)
	}
	signer, role, err := nodeSigner(config.RootDir, doc, key.PubKey(), *validatorMode)
	if err != nil {
		return err
	}
	genesisProvider := func() (*types.GenesisDoc, error) { return doc, nil }
	instance, err := node.NewNodeWithContext(ctx, config, signer, key, proxy.NewLocalClientCreator(app),
		genesisProvider, cometnode.OpenDB, node.DefaultMetricsProvider(config.Instrumentation), logger)
	if err != nil {
		return fmt.Errorf("initialize node: %w", err)
	}
	if instance.GenesisDoc().ChainID != doc.ChainID {
		return errors.New("node database belongs to a different genesis")
	}
	if err := instance.Start(); err != nil {
		return fmt.Errorf("start node: %w", err)
	}
	logger.Info("QBTC node started", "role", role, "chain_id", doc.ChainID, "node_id", key.ID())
	select {
	case <-ctx.Done():
	case <-app.Failed():
	}
	stopErr := instance.Stop()
	instance.Wait()
	if failure := app.Failure(); failure != nil {
		return fmt.Errorf("node ledger halted: %w", failure)
	}
	return stopErr
}

func nodeConfig(home, peers, rpcListen, p2pListen string) (*cfg.Config, error) {
	rpc, err := netip.ParseAddrPort(rpcListen)
	if err != nil || rpc.Port() == 0 || rpc.Addr().Zone() != "" {
		return nil, errors.New("RPC listener must be an IP address and nonzero port")
	}
	p2pAddr, err := netip.ParseAddrPort(p2pListen)
	if err != nil || p2pAddr.Port() == 0 || p2pAddr.Addr().Zone() != "" {
		return nil, errors.New("P2P listener must be an IP address and nonzero port")
	}
	if rpc.Port() == p2pAddr.Port() &&
		(rpc.Addr().Unmap() == p2pAddr.Addr().Unmap() || rpc.Addr().IsUnspecified() || p2pAddr.Addr().IsUnspecified()) {
		return nil, errors.New("RPC and P2P listeners must not overlap")
	}
	persistent := strings.Split(peers, ",")
	for i, entry := range persistent {
		entry = strings.TrimSpace(entry)
		peer, err := p2p.NewNetAddressString(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid peer %d: %w", i+1, err)
		}
		if peer.Port == 0 || peer.IP.IsUnspecified() {
			return nil, fmt.Errorf("peer %d must have a dialable address and nonzero port", i+1)
		}
		persistent[i] = entry
	}

	config := cfg.DefaultConfig().SetRoot(home)
	config.Moniker = filepath.Base(filepath.Clean(home))
	config.RPC.ListenAddress = "tcp://" + rpc.String()
	config.P2P.ListenAddress = "tcp://" + p2pAddr.String()
	config.P2P.PersistentPeers = strings.Join(persistent, ",")
	config.P2P.PexReactor = false
	config.StateSync.Enable = false
	config.Storage.DiscardABCIResponses = false
	return config, config.ValidateBasic()
}

func loadNodeKey(path string) (*p2p.NodeKey, error) {
	info, err := os.Lstat(path)
	var key *p2p.NodeKey
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("P2P key must be a private regular file")
		}
		key, err = p2p.LoadNodeKey(path)
		if err != nil {
			return nil, err
		}
		private, ok := key.PrivKey.(cometed.PrivKey)
		if !ok || len(private) != ed25519.PrivateKeySize || !bytes.Equal(private, ed25519.NewKeyFromSeed(private[:ed25519.SeedSize])) {
			return nil, errors.New("invalid Ed25519 P2P key")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		key = &p2p.NodeKey{PrivKey: cometed.GenPrivKey()}
		data, err := cmtjson.Marshal(key)
		if err != nil {
			return nil, err
		}
		if err := publishPrivateFile(path, data); errors.Is(err, os.ErrExist) {
			return loadNodeKey(path)
		} else if err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	return key, syncDirectory(filepath.Dir(path))
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
