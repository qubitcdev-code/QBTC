// Command qnr2-node runs a disposable QNR2 network on loopback or a private Docker bridge.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cfg "github.com/cometbft/cometbft/config"
	ed "github.com/cometbft/cometbft/crypto/ed25519"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/libs/log"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/proxy"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
	"github.com/qubitcdev-code/QBTC/internal/qrecheck"
	bolt "go.etcd.io/bbolt"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "inspect-snapshot" {
		return inspectSnapshotCommand(ctx, args[1:], os.Stdout)
	}
	if len(args) > 0 && args[0] == "snapshot-window" {
		return snapshotWindowCommand(ctx, args[1:], os.Stdout)
	}
	if len(args) > 0 && (args[0] == "snapshot" || args[0] == "restore") {
		return snapshotCommand(ctx, args)
	}
	if len(args) == 0 || (args[0] != "init" && args[0] != "start") {
		return errors.New("usage: qnr2-node init|start|snapshot|restore|inspect-snapshot|snapshot-window --experimental [options]")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	opt := flags.Bool("experimental", false, "enable disposable QNR2 network")
	var network labNetwork
	var root, home string
	var port, grants int
	var compact bool
	var profile storageProfile
	var residentOptions int
	if args[0] == "init" {
		flags.BoolVar(&compact, "compact-validators", false, "retain recent validator blocks and keep the observer archival")
		flags.BoolFunc("resident-index", "rebuild derived tree nodes in memory on each open", func(value string) error {
			// Preserve the original boolean syntax for existing profiles.
			residentOptions++
			var err error
			profile.resident, err = strconv.ParseBool(value)
			return err
		})
		flags.BoolFunc("packed-journal", "use lossless execution journals on new node databases", func(value string) error {
			if profile.packed || value != "true" {
				return errors.New("specify --packed-journal once to select packed storage")
			}
			profile.packed = true
			return nil
		})
		flags.BoolFunc("height-journal", "store packed rows in separate height buckets on new resident databases", func(value string) error {
			if profile.heightJournal || value != "true" {
				return errors.New("specify --height-journal once to select per-height storage")
			}
			profile.heightJournal = true
			return nil
		})
		flags.StringVar(&root, "root", "", "new network directory")
		flags.IntVar(&grants, "bench-grants", 1, "split 100 QBTC across 1..4096 independent mining grants")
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
		if profile.heightJournal && residentOptions > 1 {
			return errors.New("specify --resident-index once with --height-journal")
		}
		chain, err := initializeProfile(root, port, grants, compact, profile)
		if err == nil {
			fmt.Println(chain)
		}
		return err
	}
	if network.throughput && network.soak {
		return errors.New("choose only one of --throughput and --soak")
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
		return errors.New("invalid QNR2 home record")
	}
	return nil
}

func (network labNetwork) configuration(home string, id identity) *cfg.Config {
	cfg := cfg.DefaultConfig().SetRoot(home)
	cfg.Moniker = fmt.Sprintf("qnr2-%d", id.Index)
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
	cfg.Consensus.CreateEmptyBlocks = true
	cfg.Consensus.TimeoutCommit = time.Second
	if network.soak {
		cfg.Consensus.TimeoutCommit = 5 * time.Second
	} else if network.throughput {
		cfg.Consensus.TimeoutCommit = 250 * time.Millisecond
		// A proposal or vote can wait for both an idle gossip loop and
		// the peer's buffered writer. Shorten both waits in the local lab.
		cfg.Consensus.PeerGossipSleepDuration = 5 * time.Millisecond
		cfg.P2P.FlushThrottleTimeout = 4 * time.Millisecond
	}
	cfg.Storage.DiscardABCIResponses = false
	if id.Retention == compactProfile {
		cfg.TxIndex.Indexer = "null"
	}
	return cfg
}

type nodeHome struct {
	lock          *os.File
	id            identity
	config        *cfg.Config
	raw, manifest []byte
	doc           *types.GenesisDoc
}

func (network labNetwork) openHome(home string) (*nodeHome, error) {
	success := false
	for _, path := range []string{home, filepath.Join(home, "config"), filepath.Join(home, "data")} {
		if err := privateDir(path); err != nil {
			return nil, err
		}
	}
	// Lock the existing data directory, even when two starts name
	// different application databases. Never create a stale lock file.
	lock, err := os.Open(filepath.Join(home, "data"))
	if err != nil {
		return nil, err
	}
	defer func() {
		if !success {
			lock.Close()
		}
	}()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("exclusive QNR2 home lock: %w", err)
	}
	var id identity
	if err := readRecord(filepath.Join(home, "qnr2.json"), &id); err != nil {
		return nil, err
	}
	if !id.valid() {
		return nil, errors.New("invalid experimental node identity")
	}
	if network.trimObserverWAL && id.Index != validators {
		return nil, errors.New("--trim-observer-wal requires the non-signing observer")
	}
	config := network.configuration(home, id)
	if err := config.ValidateBasic(); err != nil {
		return nil, err
	}
	if err := id.checkRetention(config.DBDir()); err != nil {
		return nil, err
	}
	raw, err := cometnode.ReadPrivateFile(config.GenesisFile())
	if err != nil {
		return nil, err
	}
	doc, manifest, err := qledger.ParseEngineGenesis(raw)
	if err != nil {
		return nil, err
	}
	if id.Chain != doc.ChainID {
		return nil, errors.New("unexpected QNR2 network")
	}
	if err = cometnode.CheckExactStoredGenesis(config.DBDir(), doc); err != nil {
		return nil, err
	}
	success = true
	return &nodeHome{lock, id, config, raw, manifest, doc}, nil
}

type admissionLedger interface {
	abci.Application
	qrecheck.GroupChecker
}

// CometBFT v0.40.1 panics on a CheckTxAsync error during both admission
// and recheck. An outstanding mempool update can outlive the application.
// Reject that work while preserving the ledger failure for node shutdown.
type admissionApp struct {
	admissionLedger
	failure func() error
}

func (a admissionApp) stopped(err error) bool {
	return err != nil && (errors.Is(err, bolt.ErrDatabaseNotOpen) || errors.Is(err, a.failure()))
}

func (a admissionApp) CheckTx(ctx context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	res, err := a.admissionLedger.CheckTx(ctx, req)
	if a.stopped(err) {
		return &abci.ResponseCheckTx{Code: 1}, nil
	}
	return res, err
}

func (a admissionApp) RecheckGroup(txs [][]byte) ([]*abci.ResponseCheckTx, error) {
	res, err := a.admissionLedger.RecheckGroup(txs)
	if a.stopped(err) {
		rejected := make([]*abci.ResponseCheckTx, len(txs))
		for i := range rejected {
			rejected[i] = &abci.ResponseCheckTx{Code: 1}
		}
		return rejected, nil
	}
	return res, err
}

func admission(app *qledger.Application, compact bool) admissionApp {
	var local admissionLedger = app
	if compact {
		local = compactApp{app}
	}
	return admissionApp{local, app.Failure}
}

// New admissions stay serial on the mempool connection. SetCallback runs
// the initial request callback after unlock in both profiles.
func nodeClients(app *qledger.Application, compact bool) proxy.ClientCreator {
	return proxy.NewConnSyncLocalClientCreator(admission(app, compact))
}

func recheckClients(app *qledger.Application, local abci.Application) *qrecheck.Clients {
	return qrecheck.New(local, func() bool { return app.Closed() || app.Failure() != nil })
}

func closeNodeResource(result *error, resource io.Closer) {
	if err := resource.Close(); err != nil {
		*result = errors.Join(*result, err)
	}
}

func (network labNetwork) start(ctx context.Context, home string) (result error) {
	h, err := network.openHome(home)
	if err != nil {
		return err
	}
	defer closeNodeResource(&result, h.lock)
	config, doc, id := h.config, h.doc, h.id
	app, err := h.openApplication(network.snapshotPin, network.fair)
	if err != nil {
		return err
	}
	defer closeNodeResource(&result, app)
	if err = checkStartup(app, doc, config.DBDir()); err != nil {
		return fmt.Errorf("startup verification: %w", err)
	}
	data, err := cometnode.ReadPrivateFile(config.NodeKeyFile())
	if err != nil {
		return err
	}
	var peer p2p.NodeKey
	if cmtjson.Unmarshal(data, &peer) != nil {
		return errors.New("invalid QNR2 peer key")
	}
	private, ok := peer.PrivKey.(ed.PrivKey)
	if !ok || len(private) != ed25519.PrivateKeySize || !bytes.Equal(private, ed25519.NewKeyFromSeed(private[:32])) || string(peer.ID()) != id.Peers[id.Index] {
		return errors.New("wrong QNR2 peer identity")
	}
	signer, err := loadSigner(home, id, doc, peer.PubKey())
	if err != nil {
		return err
	}
	logger := log.NewFilter(log.NewTMLogger(log.NewSyncWriter(os.Stderr)), log.AllowError())

	if id.Retention == compactProfile || network.trimObserverWAL {
		tip, _ := app.Store().Tip()
		n, err := trimWAL(config.Consensus.WalFile(), tip.Height())
		if err != nil {
			logger.Error("incomplete consensus WAL cleanup", "synced", n, "err", err)
		} else if network.trimObserverWAL && n > 0 {
			// Attribute the removed prefix before the engine can rotate files.
			fmt.Printf("qnr2-observer-wal height=%d segments=%d\n", tip.Height(), n)
		}
	}
	// WAL maintenance is independent of the validator-only block policy.
	compact := id.Retention == compactProfile
	var client proxy.ClientCreator
	var checks *qrecheck.Clients
	if network.throughput {
		checks = recheckClients(app, admission(app, compact))
		client = checks
	} else {
		client = nodeClients(app, compact)
	}
	instance, err := node.NewNodeWithContext(ctx, config, signer, &peer, client,
		func() (*types.GenesisDoc, error) { return doc, nil }, network.databaseProvider(id), node.DefaultMetricsProvider(config.Instrumentation), logger)
	if err != nil {
		return constructionError(err, app, checks)
	}
	return runInstance(ctx, instance, app, doc.ChainID, checks)
}

func constructionError(err error, app *qledger.Application, checks *qrecheck.Clients) error {
	if checks == nil {
		return err
	}
	// The handshake reports errors as text and can leave clients running
	// without returning a node. Retain the original typed failures.
	return errors.Join(err, checks.Close(), checks.Failure(), app.Failure())
}

func runInstance(ctx context.Context, instance *node.Node, app *qledger.Application, chain string, checks *qrecheck.Clients) (result error) {
	var failed <-chan struct{}
	if checks != nil {
		checks.Bind(instance.Mempool().Size)
		failed = checks.Failed()
	}
	defer func() {
		if checks != nil {
			// Node.Stop does not join asynchronous pool updates or stop
			// the proxy. Drain on Start failures too, before app.Close.
			err := checks.Drain(instance.Mempool(), instance.ProxyApp())
			result = errors.Join(result, err, checks.Failure())
		}
		result = errors.Join(result, app.Failure())
	}()
	if instance.GenesisDoc().ChainID != chain {
		return errors.New("stored network mismatch")
	}
	if err := instance.Start(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-app.Failed():
	case <-failed:
	}
	if checks != nil {
		checks.Shutdown()
	}
	err := instance.Stop()
	instance.Wait()
	return err
}
