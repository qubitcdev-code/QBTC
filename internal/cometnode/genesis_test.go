package cometnode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	dbm "github.com/cometbft/cometbft-db"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmtstore "github.com/cometbft/cometbft/proto/tendermint/store"
	"github.com/cometbft/cometbft/store"
	"github.com/cometbft/cometbft/types"
)

func TestCheckStoredGenesisRecoversInterruptedEmptyStore(t *testing.T) {
	for _, createdLog := range []bool{false, true} {
		dir := t.TempDir()
		for _, name := range []string{"state", "blockstore"} {
			path := filepath.Join(dir, name+".db")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if createdLog {
				for _, file := range []string{"LOCK", "LOG"} {
					if err := os.WriteFile(filepath.Join(path, file), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		if err := CheckStoredGenesis(dir, &types.GenesisDoc{}); err != nil {
			t.Fatalf("interrupted bootstrap with log files %t: %v", createdLog, err)
		}
		for _, name := range []string{"state", "blockstore"} {
			db, err := dbm.NewGoLevelDB(name, dir)
			if err != nil {
				t.Fatalf("resume %s bootstrap: %v", name, err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestCheckStoredGenesisRejectsOrphanedBlocks(t *testing.T) {
	params := types.DefaultConsensusParams()
	params.Version.App = 2
	doc := &types.GenesisDoc{ChainID: "g2", ConsensusParams: params}
	raw, err := cmtjson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, cachedGenesis := range []bool{false, true} {
		dir := t.TempDir()
		if cachedGenesis {
			db, err := dbm.NewGoLevelDB("state", dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SetSync([]byte("genesisDoc"), raw); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		}
		db, err := dbm.NewGoLevelDB("blockstore", dir)
		if err != nil {
			t.Fatal(err)
		}
		store.SaveBlockStoreState(&cmtstore.BlockStoreState{Base: 1, Height: 2}, db)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if err := CheckStoredGenesis(dir, doc); err == nil || !strings.Contains(err.Error(), "no initialized consensus state") {
			t.Errorf("unexpected result for retained blocks with cached genesis %t: %v", cachedGenesis, err)
		}
	}
}

func TestCheckStoredGenesisRejectsUnrecoverableState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "000001.log"), []byte("retained journal"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckStoredGenesis(dir, &types.GenesisDoc{}); err == nil {
		t.Fatal("accepted a state directory with a retained journal and no database metadata")
	}
}
