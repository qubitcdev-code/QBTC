package qledger

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"

	utxo "github.com/qubitcdev-code/QBTC"
)

// SnapshotInspection describes a verified execution at Height. The
// byte and live coin limits are independent. Neither predicts a lifetime.
type SnapshotInspection struct {
	Chain           string         `json:"chain_id"`
	ManifestSHA     string         `json:"manifest_sha256"`
	SHA             string         `json:"snapshot_sha256"`
	Height          int64          `json:"height"`
	SuccessorHeight int64          `json:"successor_height"`
	Root            string         `json:"app_hash"`
	Results         string         `json:"results_hash"`
	Version         int            `json:"snapshot_version"`
	Bytes           int            `json:"snapshot_bytes"`
	MaxBytes        int            `json:"max_snapshot_bytes"`
	RemainingBytes  int            `json:"remaining_bytes"`
	Records         int            `json:"records"`
	IDs             int            `json:"permanent_ids"`
	MaxIDs          int            `json:"max_permanent_ids,omitempty"`
	RemainingIDs    *int           `json:"remaining_permanent_ids,omitempty"`
	IDPages         int            `json:"id_pages,omitempty"`
	LiveCoins       int            `json:"live_coins"`
	MaxCoins        int            `json:"max_live_coins"`
	RemainingCoins  int            `json:"remaining_live_coins"`
	Gross           utxo.Amount    `json:"gross_atoms"`
	Burned          utxo.Amount    `json:"burned_atoms"`
	Live            utxo.Amount    `json:"live_atoms"`
	Unclaimed       utxo.Amount    `json:"unclaimed_atoms"`
	Issued          [6]utxo.Amount `json:"issued_atoms"`
	Rewards         [4]utxo.Amount `json:"rewards_atoms"`
	Fees            [4]utxo.Amount `json:"fees_atoms"`
	Redeemed        [4]utxo.Amount `json:"redeemed_atoms"`
}

// InspectSnapshot verifies both external digests, the signed successor and
// all raw records. It never opens a node home or retains a wallet coin map.
func InspectSnapshot(manifestFile, file string, manifestPin, snapshotPin utxo.Hash) (*SnapshotInspection, error) {
	if manifestPin == (utxo.Hash{}) || snapshotPin == (utxo.Hash{}) {
		return nil, errSnapshot
	}
	manifest, err := readSnapshotInput(manifestFile, headerSize+maxGrants*grantSize)
	if err != nil {
		return nil, err
	}
	if sha256.Sum256(manifest) != manifestPin {
		return nil, errors.New("manifest pin mismatch")
	}
	s, g, raw, err := loadSnapshotFile(file, manifest, snapshotPin, false)
	if err != nil {
		return nil, err
	}
	if err := s.verifyTree(g); err != nil {
		return nil, err
	}
	state := s.base.state
	totals, counters := state.Totals(), state.Counters()
	left, err := counters.Outstanding(totals)
	if err != nil {
		return nil, err
	}

	// Count the same validated bytes. A later stat or reread could describe
	// a different file. The monetary header counts as exactly one record.
	var coins, ids int
	if err := s.walk(func(key, _ []byte) error {
		switch key[0] {
		case 'C':
			coins++
		case 'I':
			ids++
		}
		return nil
	}); err != nil {
		return nil, err
	}
	version, limit, maxIDs := 1, maxSnapshotSize, 0
	var remaining *int
	if string(raw[:len(snapshotMagic)]) == snapshotMagicV2 {
		version = 2
	} else if len(s.pages) > 0 {
		version, limit, maxIDs = 3, maxPagedSize, maxPagedIDs
		free := maxIDs - ids
		remaining = &free
	}
	return &SnapshotInspection{
		Chain:       s.Successor.ChainID,
		ManifestSHA: hex.EncodeToString(manifestPin[:]), SHA: hex.EncodeToString(snapshotPin[:]),
		Height: state.Height(), SuccessorHeight: s.Successor.Height,
		Root: hex.EncodeToString(s.Successor.AppHash), Results: hex.EncodeToString(s.Successor.LastResultsHash),
		Version: version, Bytes: len(raw), MaxBytes: limit, RemainingBytes: limit - len(raw),
		MaxIDs: maxIDs, RemainingIDs: remaining, IDPages: len(s.pages),
		Records: coins + ids + 1, IDs: ids, LiveCoins: coins, MaxCoins: maxSnapshotCoins, RemainingCoins: maxSnapshotCoins - coins,
		Gross: totals.Gross, Burned: totals.Burned, Live: state.Live(), Unclaimed: left,
		Issued: totals.Issued, Rewards: totals.Rewards, Fees: counters.Fees, Redeemed: counters.Redeemed,
	}, nil
}
