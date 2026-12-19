package qledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"

	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	bolt "go.etcd.io/bbolt"
)

// MaxSnapshotWindow bounds the offline scan to the engine retention horizon.
const MaxSnapshotWindow = 79

// SnapshotWindow describes an audited suffix of a local application. A
// size check never replaces an export, its independent pin or an import.
type SnapshotWindow struct {
	ChainID  string             `json:"chain_id"`
	Manifest string             `json:"manifest_sha256"`
	Tip      int64              `json:"tip"`
	MaxBytes int64              `json:"max_snapshot_bytes"`
	MaxCoins int64              `json:"max_live_coins"`
	MaxIDs   int64              `json:"max_permanent_ids,omitempty"`
	Latest   *int64             `json:"latest_fitting_height"`
	Rows     []SnapshotCapacity `json:"rows"`
}

type SnapshotCapacity struct {
	Height           int64  `json:"height"`
	AppHash          string `json:"app_hash"`
	ResultsHash      string `json:"results_hash"`
	CertificateBytes int    `json:"certificate_bytes"`
	JournalBytes     int    `json:"journal_bytes"`
	IDs              int64  `json:"permanent_ids"`
	LiveCoins        int64  `json:"live_coins"`
	Records          int64  `json:"records"`
	RequiredBytes    int64  `json:"required_bytes"`
	FitsBytes        bool   `json:"fits_bytes"`
	FitsCoins        bool   `json:"fits_coins"`
	FitsIDs          *bool  `json:"fits_ids,omitempty"`
	Version          int    `json:"snapshot_version,omitempty"`
}

type snapshotCounts struct {
	ids, coins int64
}

func (c snapshotCounts) measure(certificate, row int) (SnapshotCapacity, error) {
	return c.size(certificate, row, false)
}

func (c snapshotCounts) size(certificate, row int, paged bool) (SnapshotCapacity, error) {
	// Magic, manifest, height, two lengths, parent, decision and count.
	const framing = len(snapshotMagic) + 32 + 8 + 4 + 4 + 32 + 64 + 4
	if certificate < 1 || certificate > maxSnapshotHeader || row < 64 || row > maxSnapshotRow || c.ids < 0 || c.coins < 0 {
		return SnapshotCapacity{}, errSnapshot
	}
	n := int64(framing + certificate + row + 1 + stateHeaderSize)
	width, limit := int64(34), int64(maxSnapshotSize)
	if paged {
		n += 8
		width, limit = 32, maxPagedSize
	}
	if c.ids > (math.MaxInt64-n)/width {
		return SnapshotCapacity{}, errSnapshot
	}
	n += c.ids * width
	if c.coins > (math.MaxInt64-n)/94 {
		return SnapshotCapacity{}, errSnapshot
	}
	n += c.coins * 94
	r := SnapshotCapacity{
		CertificateBytes: certificate, JournalBytes: row,
		IDs: c.ids, LiveCoins: c.coins, Records: c.ids + c.coins + 1,
		RequiredBytes: n, FitsBytes: n <= limit, FitsCoins: c.coins <= maxSnapshotCoins,
	}
	if paged {
		ok := c.ids > 0 && c.ids <= maxPagedIDs
		r.FitsIDs = &ok
		r.FitsBytes = r.FitsBytes && n-width*c.ids <= maxSnapshotSize
		if r.FitsBytes && r.FitsCoins && ok {
			r.Version = 3
		}
	} else if r.FitsBytes && r.FitsCoins {
		r.Version = 1
		if r.Records > maxV1Records {
			r.Version = 2
		}
	}
	return r, nil
}

// Reverse in transaction order from last to first. An earlier transfer
// can create intermediate outputs spent later within the same block.
func (c *snapshotCounts) undo(network utxo.Hash, b Block) error {
	for i := len(b.Transactions) - 1; i >= 0; i-- {
		raw := b.Transactions[i]
		inputs, outputs := 0, 1
		if bytes.HasPrefix(raw, []byte(qclaims.Magic)) {
			if len(raw) != qclaims.WireSize || !bytes.Equal(raw[4:36], network[:]) {
				return errSnapshot
			}
		} else {
			if !bytes.HasPrefix(raw, []byte(magic)) {
				return errSnapshot
			}
			tx, err := utxo.DecodeTransaction(raw[len(magic):])
			if err != nil || tx.NetworkID != network {
				return errSnapshot
			}
			inputs, outputs = len(tx.Inputs), len(tx.Outputs)
		}
		if c.ids < 1 || c.coins < int64(outputs) || c.coins-int64(outputs) > math.MaxInt64-int64(inputs) {
			return errSnapshot
		}
		c.ids--
		c.coins += int64(inputs - outputs)
	}
	return nil
}

// SnapshotWindow takes the verified engine successors H+1 through T.
// The caller checks the decided blocks, ABCI requests and local engine
// state. Count the tip once, then walk the matching audited journal back
// through the bounded suffix without reconstructing a tree per height.
func (a *Application) SnapshotWindow(ctx context.Context, successors []*types.SignedHeader) (SnapshotWindow, error) {
	return a.snapshotWindow(ctx, successors, false)
}

// PagedSnapshotWindow uses the v3 envelope and permanent ID page budget.
func (a *Application) PagedSnapshotWindow(ctx context.Context, successors []*types.SignedHeader) (SnapshotWindow, error) {
	return a.snapshotWindow(ctx, successors, true)
}

func (a *Application) snapshotWindow(ctx context.Context, successors []*types.SignedHeader, paged bool) (SnapshotWindow, error) {
	var w SnapshotWindow
	err := a.view(func(tx *bolt.Tx, s State) error {
		store := a.store
		first := s.height - int64(len(successors))
		if a.pending != nil || store.failure != nil || len(successors) == 0 || len(successors) > MaxSnapshotWindow || first < 1 || first < store.base {
			return errSnapshot
		}
		light, err := NewLight(store.manifest)
		if err != nil {
			return err
		}
		pin := sha256.Sum256(store.manifest)
		w = SnapshotWindow{ChainID: a.doc.ChainID, Manifest: hex.EncodeToString(pin[:]), Tip: s.height,
			MaxBytes: maxSnapshotSize, MaxCoins: maxSnapshotCoins, Rows: make([]SnapshotCapacity, len(successors))}
		if paged {
			w.MaxIDs = maxPagedIDs
			w.MaxBytes = maxPagedSize
		}
		var counts snapshotCounts
		var header bool
		if err := s.index.Walk(tx, func(k, v []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			switch {
			case len(k) == 1 && k[0] == 'H' && !header && bytes.Equal(v, s.header()):
				header = true
			case len(k) == 33 && k[0] == 'I' && len(v) == 1 && v[0] == 1:
				counts.ids++
			case len(k) == 37 && k[0] == 'C' && len(v) == coinSize:
				counts.coins++
			default:
				return errSnapshot
			}
			return nil
		}); err != nil {
			return err
		}
		log, idx := tx.Bucket(journal), tx.Bucket(decisions)
		if !header || log == nil || idx == nil {
			return errSnapshot
		}
		read := func(h int64) (Block, []byte, error) {
			key := heightKey(h)
			raw, d := log.Get(key), idx.Get(key)
			if len(raw) < 64 || len(d) != 64 || !bytes.Equal(d, fingerprint(utxo.Hash(d[:32]), raw)) {
				return Block{}, nil, errSnapshot
			}
			b, err := decodeBlock(h, raw[64:])
			return b, raw, err
		}
		next, _, err := read(s.height)
		if err != nil {
			return err
		}
		for i := len(successors) - 1; i >= 0; i-- {
			if err := ctx.Err(); err != nil {
				return err
			}
			h := first + int64(i)
			signed := successors[i]
			if light.VerifyHeader(h+1, signed) != nil {
				return errSnapshot
			}
			cert, err := signed.ToProto().Marshal()
			if err != nil || matchSuccessor(cert, next) != nil {
				return errSnapshot
			}
			if h == store.base {
				prior, err := decodeSuccessor(store.certificate)
				if err != nil || !prior.Commit.BlockID.Equals(signed.Commit.BlockID) {
					return errSnapshot
				}
			}
			if err := counts.undo(s.network, next); err != nil {
				return err
			}
			b, raw, err := read(h)
			if err != nil || !bytes.Equal(raw[:32], signed.AppHash) || !bytes.Equal(b.Hash[:], signed.LastBlockID.Hash) || !signed.Time.After(b.Time) ||
				!bytes.Equal(signed.LastResultsHash, sm.TxResultsHash(response(utxo.Hash(raw[:32]), len(b.Transactions)).TxResults)) {
				return errSnapshot
			}
			r, err := counts.size(len(cert), len(raw), paged)
			if err != nil {
				return err
			}
			r.Height = h
			r.AppHash = hex.EncodeToString(signed.AppHash)
			r.ResultsHash = hex.EncodeToString(signed.LastResultsHash)
			w.Rows[i] = r
			if r.Version != 0 && w.Latest == nil {
				w.Latest = &h
			}
			next = b
		}
		return ctx.Err()
	})
	if err != nil {
		return SnapshotWindow{}, err
	}
	return w, nil
}
