package cometnode

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"reflect"

	dbm "github.com/cometbft/cometbft-db"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// CheckStoredGenesis checks the node CLI's GoLevelDB state before opening its
// application for writes or loading signing material. A fresh home has no state DB.
func CheckStoredGenesis(dir string, expected *types.GenesisDoc) error {
	return checkGenesis(dir, expected, false)
}

// CheckExactStoredGenesis additionally verifies the entire pinned genesis and
// fixed consensus parameters on networks without validator or parameter updates.
func CheckExactStoredGenesis(dir string, expected *types.GenesisDoc) error {
	return checkGenesis(dir, expected, true)
}

func checkGenesis(dir string, expected *types.GenesisDoc, exact bool) error {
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
		if exact {
			want, err := cmtjson.Marshal(expected)
			if err != nil {
				return err
			}
			if !bytes.Equal(raw, want) {
				return errors.New("cached genesis disagrees with provisioned genesis")
			}
		}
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
	if exact {
		if len(raw) == 0 || !reflect.DeepEqual(current.ConsensusParams, *expected.ConsensusParams) {
			return errors.New("stored consensus parameters or genesis changed")
		}
		var validators []*types.Validator
		for _, v := range expected.Validators {
			validators = append(validators, types.NewValidator(v.PubKey, v.Power))
		}
		hash := types.NewValidatorSet(validators).Hash()
		if current.Validators == nil || current.NextValidators == nil || !bytes.Equal(hash, current.Validators.Hash()) || !bytes.Equal(hash, current.NextValidators.Hash()) {
			return errors.New("stored validator set changed")
		}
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
