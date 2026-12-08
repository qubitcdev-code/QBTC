package cometnode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	dbm "github.com/cometbft/cometbft-db"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// CheckStoredGenesis checks the node CLI's GoLevelDB state before opening its
// application for writes or loading signing material. A fresh home has no state DB.
func CheckStoredGenesis(dir string, expected *types.GenesisDoc) error {
	if _, err := os.Stat(filepath.Join(dir, "state.db")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	db, err := dbm.NewGoLevelDBWithOpts("state", dir, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	if err != nil {
		return err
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
	if !current.IsEmpty() && (current.ChainID != expected.ChainID ||
		current.ConsensusParams.Version.App != expected.ConsensusParams.Version.App) {
		return errors.New("stored consensus state has a different network or application version")
	}
	return nil
}
