package main

import (
	"context"
	"errors"
	"flag"
	"net/netip"

	dbm "github.com/cometbft/cometbft-db"
	cfg "github.com/cometbft/cometbft/config"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/qindex"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// A zero-value labNetwork uses loopback. Docker addressing is an explicit
// runtime choice and does not change the genesis or the provisioned homes.
type labNetwork struct {
	subnet          netip.Prefix
	snapshotPin     string
	soak            bool
	fair            bool
	throughput      bool
	trimObserverWAL bool
}

func (n *labNetwork) register(flags *flag.FlagSet) {
	pinOption(flags, "snapshot-pin", "SHA-256 of the restored compact application base", &n.snapshotPin)
	flags.BoolVar(&n.throughput, "throughput", false, "use a 250 ms commit timeout, 20 ms idle gossip, larger write buffers, paced observer tables and bounded parallel rechecks for local throughput tests")
	flags.BoolVar(&n.fair, "fair", false, "enable experimental fee ordering for independent transfers")
	flags.BoolVar(&n.soak, "soak", false, "use a five-second commit timeout for endurance tests")
	flags.BoolFunc("trim-observer-wal", "remove obsolete sealed observer WAL segments before startup", func(v string) error {
		if n.trimObserverWAL || v != "true" {
			return errors.New("specify --trim-observer-wal once to request observer WAL cleanup")
		}
		n.trimObserverWAL = true
		return nil
	})
	flags.Func("docker-subnet", "private IPv4 /24 for the isolated Docker lab", func(value string) error {
		if n.subnet.IsValid() {
			return errors.New("specify --docker-subnet only once")
		}
		p, err := netip.ParsePrefix(value)
		if err != nil || !p.Addr().Is4() || !p.Addr().IsPrivate() || p.Bits() != 24 || p != p.Masked() || value != p.String() {
			return errors.New("expected a canonical RFC 1918 IPv4 /24 network")
		}
		n.subnet = p
		return nil
	})
}

func (n labNetwork) databaseProvider(pacing context.Context, id identity) cfg.DBProvider {
	if !n.throughput {
		return cometnode.OpenDB
	}
	return func(ctx *cfg.DBContext) (dbm.DB, error) {
		o := id.tableOptions(ctx.ID)
		if id.Index == validators && ctx.ID == "tx_index" && dbm.BackendType(ctx.Config.DBBackend) == dbm.GoLevelDBBackend {
			return qindex.Open(pacing, ctx.Config.DBDir(), opt.Options{WriteBuffer: o.WriteBuffer, BlockSize: o.BlockSize})
		}
		return o.OpenDB(ctx)
	}
}

// Vary the threshold across validators ingesting the same blocks on one disk.
// The observer retains full history. No additional stores are opened.
func (id identity) tableOptions(store string) cometnode.TableOptions {
	const mib = 1 << 20
	switch store {
	case "blockstore":
		return cometnode.TableOptions{WriteBuffer: min(20+4*id.Index, 32) * mib}
	case "tx_index":
		if id.Index == validators {
			// Several signed transfers fit in one observer table block.
			// Limit the additional read cost of a point lookup.
			return cometnode.TableOptions{WriteBuffer: 64 * mib, BlockSize: 16 << 10}
		}
		return cometnode.TableOptions{WriteBuffer: 24 * mib}
	}
	return cometnode.TableOptions{}
}

func (n labNetwork) host(index int) netip.Addr {
	if !n.subnet.IsValid() {
		return netip.MustParseAddr("127.0.0.1")
	}
	addr := n.subnet.Addr().As4()
	addr[3] = byte(10 + index)
	return netip.AddrFrom4(addr)
}
