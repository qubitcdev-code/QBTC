package nativelab

import (
	"os"
	"path/filepath"
	"testing"

	db "github.com/cometbft/cometbft-db"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
)

func TestStartupBootstrap(t *testing.T) {
	dir := t.TempDir()
	a := application(t, filepath.Join(dir, "application"))
	defer a.Close()
	must(t, a.CheckStartup(dir))
	for _, name := range []string{"state.db", "blockstore.db"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal("startup created", name)
		}
	}
	genesis, err := sm.MakeGenesisState(a.doc)
	must(t, err)
	save := func(s sm.State) {
		d, err := db.NewGoLevelDB("state", dir)
		must(t, err)
		history := sm.NewStore(d, sm.StoreOptions{})
		must(t, history.Save(s))
		must(t, history.Close())
	}
	save(genesis)
	must(t, a.CheckStartup(dir))
	hash := a.store.genesis.AppHash()
	genesis.Version.Consensus.App = AppVersion
	genesis.AppHash = hash[:]
	genesis.LastResultsHash = sm.TxResultsHash(nil)
	save(genesis)
	if a.CheckStartup(dir) == nil {
		t.Fatal("accepted missing initialized ledger")
	}
	_, init := profile(t)
	_, err = a.InitChain(t.Context(), init)
	must(t, err)
	must(t, a.CheckStartup(dir))
	must(t, a.CheckStartup(t.TempDir()))
	genesis.AppHash[0] ^= 1
	save(genesis)
	if a.CheckStartup(dir) == nil {
		t.Fatal("accepted wrong genesis hash")
	}
}

func TestStartupRejectsOrphanedData(t *testing.T) {
	for name, key := range map[string]string{"blockstore": "H:1", "state": "abciResponsesKey:1"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			a := application(t, filepath.Join(dir, "application"))
			defer a.Close()
			d, err := db.NewGoLevelDB(name, dir)
			must(t, err)
			must(t, d.SetSync([]byte(key), []byte("orphan")))
			must(t, d.Close())
			if a.CheckStartup(dir) == nil {
				t.Fatal("accepted orphaned data")
			}
		})
	}
}

func useRuntimeBlockStore(t *testing.T, dir string) {
	t.Helper()
	must(t, os.Rename(filepath.Join(dir, "blocks.db"), filepath.Join(dir, "blockstore.db")))
}

func TestStartupSynced(t *testing.T) {
	dir := t.TempDir()
	t.Run("write", func(t *testing.T) {
		r := openRig(t, dir, interruption{})
		chain := r.initialize(t)
		prev := &types.Commit{}
		for range 3 {
			chain, prev = r.advance(t, chain, prev)
		}
	})
	useRuntimeBlockStore(t, dir)
	a := application(t, filepath.Join(dir, "application"))
	defer a.Close()
	must(t, a.CheckStartup(dir))
	if a.CheckStartup(t.TempDir()) == nil {
		t.Fatal("accepted missing consensus")
	}
	fresh := application(t, filepath.Join(dir, "empty"))
	defer fresh.Close()
	if fresh.CheckStartup(dir) == nil {
		t.Fatal("accepted missing application")
	}
	d, err := db.NewGoLevelDB("state", dir)
	must(t, err)
	history := sm.NewStore(d, sm.StoreOptions{})
	chain, err := history.Load()
	must(t, err)
	chain.Version.Consensus.Block++
	must(t, history.Save(chain))
	must(t, history.Close())
	if a.CheckStartup(dir) == nil {
		t.Fatal("accepted changed consensus block version")
	}
	d, err = db.NewGoLevelDB("state", dir)
	must(t, err)
	history = sm.NewStore(d, sm.StoreOptions{})
	chain.Version.Consensus.Block--
	chain.LastResultsHash[0] ^= 1
	must(t, history.Save(chain))
	must(t, history.Close())
	if a.CheckStartup(dir) == nil {
		t.Fatal("accepted changed results")
	}
}

func TestStartupInterrupted(t *testing.T) {
	for _, point := range []string{"finalize", "commit", "engine"} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			interrupt(t, dir, 2, point)
			useRuntimeBlockStore(t, dir)
			a := application(t, filepath.Join(dir, "application"))
			defer a.Close()
			must(t, a.CheckStartup(dir))
			if point == "finalize" {
				must(t, os.Rename(filepath.Join(dir, "state.db"), filepath.Join(dir, "removed.db")))
			} else {
				d, err := db.NewGoLevelDB("state", dir)
				must(t, err)
				must(t, d.DeleteSync([]byte("lastABCIResponseKey")))
				must(t, d.Close())
			}
			if a.CheckStartup(dir) == nil {
				t.Fatal("accepted incomplete interruption evidence")
			}
		})
	}
}
