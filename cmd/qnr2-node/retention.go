package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

const (
	compactProfile       = "compact-v1"
	retentionFile        = "qnr2-retention"
	historyWindow  int64 = 64
	pruneInterval  int64 = 16
)

func (id identity) retentionMarker() []byte {
	return []byte(id.Retention + "\n" + id.Chain + "\n" + id.Peers[id.Index] + "\n")
}

// Require a second marker in the data directory to catch accidental
// changes to the home record or a mismatched data restore.
func (id identity) checkRetention(dir string) error {
	raw, err := cometnode.ReadPrivateFile(filepath.Join(dir, retentionFile))
	if id.Retention == "" && os.IsNotExist(err) {
		return nil
	}
	if err != nil || id.Retention != compactProfile || !id.valid() || !bytes.Equal(raw, id.retentionMarker()) {
		return errors.New("inconsistent QNR2 retention profile")
	}
	if _, err := os.Lstat(filepath.Join(dir, "tx_index.db")); !os.IsNotExist(err) {
		return errors.New("compact validator cannot use an existing transaction index")
	}
	return nil
}

// CometBFT serializes the consensus connection. Only a new durable
// application commit can request deletion of earlier engine history.
type compactApp struct{ *qledger.Application }

func (a compactApp) Commit(ctx context.Context, req *abci.RequestCommit) (*abci.ResponseCommit, error) {
	before, _ := a.Store().Tip()
	res, err := a.Application.Commit(ctx, req)
	if err != nil {
		return nil, err
	}
	after, _ := a.Store().Tip()
	h := after.Height()
	if h > before.Height() && h > historyWindow && h%pruneInterval == 0 {
		res.RetainHeight = h - historyWindow + 1
	}
	return res, nil
}
