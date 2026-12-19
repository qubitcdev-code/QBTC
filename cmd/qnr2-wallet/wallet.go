package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	rpc "github.com/cometbft/cometbft/rpc/client"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

var errRequest = errors.New("invalid wallet parameters")

func parseHash(text string) (utxo.Hash, error) {
	var h utxo.Hash
	if len(text) != 64 || text != strings.ToLower(text) {
		return h, errRequest
	}
	_, err := hex.Decode(h[:], []byte(text))
	if err != nil {
		return utxo.Hash{}, errRequest
	}
	return h, nil
}

func parsePoints(names []string) ([]utxo.Outpoint, error) {
	if len(names) < 1 || len(names) > qledger.MaxQueryPoints {
		return nil, errRequest
	}
	points := make([]utxo.Outpoint, len(names))
	for i, name := range names {
		id, s, ok := strings.Cut(name, ":")
		n, err := strconv.ParseUint(s, 10, 32)
		if !ok || err != nil || strconv.FormatUint(n, 10) != s {
			return nil, errRequest
		}
		hash, err := parseHash(id)
		if err != nil {
			return nil, err
		}
		points[i] = utxo.Outpoint{TxID: hash, Index: uint32(n)}
	}
	if _, err := qledger.EncodePoints(points); err != nil {
		return nil, errRequest
	}
	return points, nil
}

type checkpoint struct {
	Chain       string    `json:"chain"`
	Height      int64     `json:"height,string"`
	AppHash     string    `json:"app_hash"`
	ResultsHash string    `json:"results_hash"`
	Successor   string    `json:"successor"`
	SignedAt    time.Time `json:"signed_at"`
}

func checkpointOf(next *types.SignedHeader) checkpoint {
	return checkpoint{
		Chain: next.ChainID, Height: next.Height - 1, SignedAt: next.Time,
		AppHash:     hex.EncodeToString(next.AppHash),
		ResultsHash: hex.EncodeToString(next.LastResultsHash),
		Successor:   hex.EncodeToString(next.Commit.BlockID.Hash),
	}
}

type coinResult struct {
	Point   string `json:"point"`
	Present bool   `json:"present"`
	Owner   string `json:"owner,omitempty"`
	Atoms   string `json:"atoms,omitempty"`
	QBTC    string `json:"qbtc,omitempty"`
	First   string `json:"first_height,omitempty"`
}

type snapshot struct {
	checkpoint
	Coins      []coinResult `json:"coins"`
	Owner      string       `json:"owner,omitempty"`
	KnownAtoms string       `json:"known_atoms,omitempty"`
	KnownQBTC  string       `json:"known_qbtc,omitempty"`
}

func amounts(names []string, owner string, coins []*qledger.Coin) (snapshot, error) {
	var total utxo.Amount
	out := snapshot{Owner: owner}
	for i, c := range coins {
		result := coinResult{Point: names[i], Present: c != nil}
		if c != nil {
			result.Owner = hex.EncodeToString(c.Owner[:])
			result.Atoms = c.Value.String()
			result.QBTC = c.Value.QBTCString()
			result.First = strconv.FormatInt(c.First, 10)
			if owner == result.Owner {
				var err error
				total, err = total.Add(c.Value)
				if err != nil {
					return snapshot{}, err
				}
			}
		}
		out.Coins = append(out.Coins, result)
	}
	if owner != "" {
		out.KnownAtoms = total.String()
		out.KnownQBTC = total.QBTCString()
	}
	return out, nil
}

func (w *wallet) coins(ctx context.Context, points []utxo.Outpoint, minimum int64) ([]*qledger.Coin, *types.SignedHeader, error) {
	data, err := qledger.EncodePoints(points)
	if err != nil {
		return nil, nil, errRequest
	}
	r, err := w.peer.ABCIQueryWithOptions(ctx, qledger.UTXOPath, data, rpc.ABCIQueryOptions{Prove: true})
	if err != nil || r == nil || r.Response.Code != 0 {
		return nil, nil, errUnavailable
	}
	h := r.Response.Height
	if h < 1 || h == math.MaxInt64 || h < minimum || (w.last != nil && h+1 < w.last.Height) {
		return nil, nil, errStale
	}
	signed, err := w.header(ctx, h+1)
	if err != nil {
		return nil, nil, err
	}
	coins, err := w.light.VerifyCoins(points, &r.Response, signed)
	if err != nil {
		return nil, nil, errUnavailable
	}
	return coins, signed, nil
}

type submission struct {
	checkpoint
	Admission string `json:"admission"`
	Hash      string `json:"hash"`
	BodyID    string `json:"body_id"`
	Fee       string `json:"fee_atoms"`
}

func (w *wallet) submit(ctx context.Context, text string, minimum int64) (any, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || base64.StdEncoding.EncodeToString(raw) != text {
		return nil, errRequest
	}
	points, err := qledger.TransferInputs(w.network, raw)
	if err != nil {
		return nil, errRequest
	}
	coins, signed, err := w.coins(ctx, points, minimum)
	if err != nil {
		return nil, err
	}
	id, fee, err := qledger.PreviewTransfer(w.network, signed.Height, raw, coins)
	if err != nil {
		return nil, errors.New("transfer does not match verified inputs")
	}
	hash := sha256.Sum256(raw)
	out := submission{checkpointOf(signed), "unknown", hex.EncodeToString(hash[:]), hex.EncodeToString(id[:]), fee.String()}
	// Refuse an expired preview before the first send. After that send a
	// timeout still means unknown admission and must never trigger a retry.
	if err = w.publishLatest(ctx, signed, minimum); err != nil {
		return nil, err
	}
	ack, err := w.peer.BroadcastTxSync(context.WithValue(ctx, broadcastKey{}, true), raw)
	if err == nil && ack != nil && bytes.Equal(ack.Hash, hash[:]) {
		out.Admission = "rejected"
		if ack.Code == 0 {
			out.Admission = "admitted"
		}
	}
	return out, nil
}

type receipt struct {
	checkpoint
	Hash      string `json:"hash"`
	Index     uint32 `json:"index"`
	Confirmed bool   `json:"confirmed"`
}

func (w *wallet) receipt(ctx context.Context, text string) (any, error) {
	hash, err := parseHash(text)
	if err != nil {
		return nil, err
	}
	tx, err := readUntil(ctx, func() (*ctypes.ResultTx, error) { return w.peer.Tx(ctx, hash[:], true) })
	if err != nil || tx.Height < 1 || tx.Height == math.MaxInt64 {
		return nil, errUnavailable
	}
	current, err := w.header(ctx, tx.Height)
	if err != nil {
		return nil, err
	}
	next, err := w.header(ctx, tx.Height+1)
	if err != nil {
		return nil, err
	}
	if w.light.VerifyReceipt(hash, tx, current, next) != nil || next.Time.After(time.Now().Add(5*time.Second)) {
		return nil, errUnavailable
	}
	if w.last != nil && (!consistent(w.last, current) || !consistent(w.last, next)) {
		return nil, errStale
	}
	if !w.consistentWithIndex(current) || !w.consistentWithIndex(next) {
		return nil, errStale
	}
	return receipt{checkpointOf(next), text, tx.Index, true}, nil
}

func (w *wallet) execute(ctx context.Context, req request) (any, error) {
	select {
	case w.busy <- struct{}{}:
		defer func() { <-w.busy }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if w.failed {
		return nil, errCheckpoint
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	minimum := int64(1)
	if req.MinHeight != "" {
		n, err := strconv.ParseInt(req.MinHeight, 10, 64)
		if err != nil || n < 1 || strconv.FormatInt(n, 10) != req.MinHeight {
			return nil, errRequest
		}
		minimum = n
	}
	switch req.Method {
	case "discover":
		return w.index.discover(req, minimum)
	case "discover_live":
		return w.discoverLive(ctx, req, minimum)
	case "status":
		signed, err := w.header(ctx, 0)
		if err != nil || w.light.VerifyHeader(signed.Height, signed) != nil {
			return nil, errUnavailable
		}
		if err = w.publishLatest(ctx, signed, minimum); err != nil {
			return nil, err
		}
		return checkpointOf(signed), nil
	case "coins":
		points, err := parsePoints(req.Points)
		if err != nil {
			return nil, err
		}
		if req.Owner != "" {
			if _, err = parseHash(req.Owner); err != nil {
				return nil, err
			}
		}
		coins, signed, err := w.coins(ctx, points, minimum)
		if err != nil {
			return nil, err
		}
		out, err := amounts(req.Points, req.Owner, coins)
		if err != nil {
			return nil, err
		}
		if err = w.publishLatest(ctx, signed, minimum); err != nil {
			return nil, err
		}
		out.checkpoint = checkpointOf(signed)
		return out, nil
	case "submit":
		return w.submit(ctx, req.SignedTx, minimum)
	case "receipt":
		return w.receipt(ctx, req.Hash)
	}
	return nil, errRequest
}
