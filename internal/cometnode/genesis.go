package cometnode

import (
	"errors"
	"fmt"
	"os"

	dbm "github.com/cometbft/cometbft-db"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// CheckStoredGenesis checks the node CLI's GoLevelDB state before opening its
// application for writes or loading signing material. A fresh home has no state DB.
func CheckStoredGenesis(dir string, expected *types.GenesisDoc) error {
	db, err := openStoredDB("state", dir)
	if err != nil {
		return err
	}
	if db == nil {
		return requireEmptyBlockStore(dir)
	}
	defer db.Close()

	// CometBFT v0.40.1 can persist its genesis before persisting consensus state.
	raw, err := db.Get([]byte("genesisDoc"))
	if err != nil {
		return err
	}
	if len(raw) != 0 {
		var stored types.GenesisDoc
		if err := cmtjson.Unmarshal(raw, &stored); err != nil {
			return fmt.Errorf("decode stored consensus genesis: %w", err)
		}
		if stored.ChainID != expected.ChainID || stored.ConsensusParams == nil ||
			stored.ConsensusParams.Version.App != expected.ConsensusParams.Version.App {
			return errors.New("stored consensus genesis has a different network or application version")
		}
	}
	current, err := state.NewStore(db, state.StoreOptions{}).Load()
	if err != nil {
		return err
	}
	if current.IsEmpty() {
		return requireEmptyBlockStore(dir)
	}
	if current.ChainID != expected.ChainID ||
		current.ConsensusParams.Version.App != expected.ConsensusParams.Version.App {
		return errors.New("stored consensus state has a different network or application version")
	}
	return nil
}

func openStoredDB(name, dir string) (*dbm.GoLevelDB, error) {
	db, err := dbm.NewGoLevelDBWithOpts(name, dir, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	// LevelDB distinguishes an incomplete empty bootstrap from missing metadata
	// for an existing database, which it reports as corruption.
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open stored %s: %w", name, err)
	}
	return db, nil
}

// Retained block data needs initialized consensus state to identify its chain.
func requireEmptyBlockStore(dir string) error {
	db, err := openStoredDB("blockstore", dir)
	if err != nil || db == nil {
		return err
	}
	defer db.Close()
	entries, err := db.Iterator(nil, nil)
	if err != nil {
		return err
	}
	defer entries.Close()
	if entries.Valid() {
		return errors.New("stored block data has no initialized consensus state")
	}
	return entries.Error()
}
