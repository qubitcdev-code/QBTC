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
	"github.com/cometbft/cometbft/libs/tempfile"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/proxy"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/abciapp"
	"github.com/qubitcdev-code/QBTC/genesis"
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

func startObserver(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("start", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	home := flags.String("home", "", "observer node home")
	peers := flags.String("peers", "", "comma-separated persistent P2P peers")
	rpcListen := flags.String("rpc-listen", "127.0.0.1:26657", "RPC IP address and port")
	p2pListen := flags.String("p2p-listen", "0.0.0.0:26656", "P2P IP address and port")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *home == "" || *peers == "" || flags.NArg() != 0 {
		return errors.New("start requires --home PATH and --peers ID@HOST:PORT[,ID@HOST:PORT...]")
	}
	config, err := observerConfig(*home, *peers, *rpcListen, *p2pListen)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(config.GenesisFile())
	if err != nil {
		return fmt.Errorf("read observer genesis: %w", err)
	}
	_, doc, err := genesis.ParseCometGenesis(raw)
	if err != nil {
		return fmt.Errorf("validate observer genesis: %w", err)
	}
	logger := log.NewTMLogger(log.NewSyncWriter(stderr))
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
		return fmt.Errorf("create observer data directory: %w", err)
	}
	app, err := abciapp.Open(filepath.Join(config.DBDir(), "utxo.db"), raw)
	if err != nil {
		return fmt.Errorf("open observer ledger: %w", err)
	}
	defer app.Close()

	// The open ledger locks this node home while its identity is loaded or created.
	key, err := loadObserverKey(config.NodeKeyFile())
	if err != nil {
		return fmt.Errorf("prepare observer P2P identity: %w", err)
	}
	publicKey := key.PubKey()
	for _, validator := range doc.Validators {
		if bytes.Equal(publicKey.Address(), validator.Address) {
			return errors.New("observer identity matches a genesis validator address")
		}
	}
	genesisProvider := func() (*types.GenesisDoc, error) { return doc, nil }
	observer, err := node.NewNodeWithContext(ctx, config, observerIdentity{publicKey}, key, proxy.NewLocalClientCreator(app),
		genesisProvider, cfg.DefaultDBProvider, node.DefaultMetricsProvider(config.Instrumentation), logger)
	if err != nil {
		return fmt.Errorf("initialize observer: %w", err)
	}
	if observer.GenesisDoc().ChainID != doc.ChainID {
		return errors.New("observer database belongs to a different genesis")
	}
	if err := observer.Start(); err != nil {
		return fmt.Errorf("start observer: %w", err)
	}
	logger.Info("QBTC observer started", "chain_id", doc.ChainID, "node_id", key.ID())
	select {
	case <-ctx.Done():
	case <-app.Failed():
	}
	stopErr := observer.Stop()
	observer.Wait()
	if failure := app.Failure(); failure != nil {
		return fmt.Errorf("observer ledger halted: %w", failure)
	}
	return stopErr
}

func observerConfig(home, peers, rpcListen, p2pListen string) (*cfg.Config, error) {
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

func loadObserverKey(path string) (*p2p.NodeKey, error) {
	info, err := os.Lstat(path)
	var key *p2p.NodeKey
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("observer P2P key must be a private regular file")
		}
		key, err = p2p.LoadNodeKey(path)
		if err != nil {
			return nil, err
		}
		private, ok := key.PrivKey.(cometed.PrivKey)
		if !ok || len(private) != ed25519.PrivateKeySize || !bytes.Equal(private, ed25519.NewKeyFromSeed(private[:ed25519.SeedSize])) {
			return nil, errors.New("invalid observer Ed25519 P2P key")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		key = &p2p.NodeKey{PrivKey: cometed.GenPrivKey()}
		data, err := cmtjson.Marshal(key)
		if err != nil {
			return nil, err
		}
		if err := tempfile.WriteFileAtomic(path, data, 0600); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return key, dir.Sync()
}
