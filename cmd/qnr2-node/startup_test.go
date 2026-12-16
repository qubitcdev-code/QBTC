package main

import (
	"os"
	"path/filepath"
	"testing"

	db "github.com/cometbft/cometbft-db"
	abci "github.com/cometbft/cometbft/abci/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func TestQNR2Bootstrap(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(t.TempDir(), "lab")
	_, err := initialize(root, 28656, 1, false)
	must(err)
	raw, err := os.ReadFile(filepath.Join(root, "node0", "config", "genesis.json"))
	must(err)
	doc, _, err := qledger.ParseEngineGenesis(raw)
	must(err)
	dir := filepath.Join(root, "node0", "data")
	app, err := qledger.OpenApplication(filepath.Join(dir, "qnr2.db"), raw)
	must(err)
	defer app.Close()
	must(checkStartup(app, doc, dir))
	chain, err := sm.MakeGenesisState(doc)
	must(err)
	save := func() {
		d, err := db.NewGoLevelDB("state", dir)
		must(err)
		history := sm.NewStore(d, sm.StoreOptions{})
		must(history.Save(chain))
		must(history.Close())
	}
	save()
	must(checkStartup(app, doc, dir))
	hash := app.GenesisRoot()
	chain.Version.Consensus.App = qledger.AppVersion
	chain.AppHash = hash[:]
	chain.LastResultsHash = sm.TxResultsHash(nil)
	save()
	if checkStartup(app, doc, dir) == nil {
		t.Fatal("accepted missing initialization")
	}
	params := doc.ConsensusParams.ToProto()
	_, err = app.InitChain(t.Context(), &abci.RequestInitChain{Time: doc.GenesisTime, ChainId: doc.ChainID, InitialHeight: 1, Validators: types.TM2PB.ValidatorUpdates(chain.Validators), ConsensusParams: &params, AppStateBytes: doc.AppState})
	must(err)
	must(checkStartup(app, doc, dir))
	chain.AppHash[0] ^= 1
	save()
	if checkStartup(app, doc, dir) == nil {
		t.Fatal("accepted inconsistent genesis")
	}
	for name, key := range map[string]string{"blockstore": "H:1", "state": "abciResponsesKey:1"} {
		orphan := t.TempDir()
		d, err := db.NewGoLevelDB(name, orphan)
		must(err)
		must(d.SetSync([]byte(key), []byte("orphan")))
		must(d.Close())
		if checkStartup(app, doc, orphan) == nil {
			t.Fatal("accepted orphaned data", name)
		}
	}
}
