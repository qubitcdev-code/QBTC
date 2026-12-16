package qledger

import (
	"bytes"
	"context"
	"errors"

	abci "github.com/cometbft/cometbft/abci/types"
	crypto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

const (
	UTXOPath       = "/qnr2/v1/utxo"
	MaxQueryPoints = 16
	pointSize      = 36
	coinSize       = 57
	proofType      = "qnr2:utxo:v1"
)

func validPoints(raw []byte) bool {
	if len(raw) == 0 || len(raw) > MaxQueryPoints*pointSize || len(raw)%pointSize != 0 {
		return false
	}
	seen := make(map[[pointSize]byte]bool)
	for len(raw) != 0 {
		p := [pointSize]byte(raw)
		if seen[p] {
			return false
		}
		seen[p] = true
		raw = raw[pointSize:]
	}
	return true
}

// EncodePoints encodes a bounded batch of distinct outpoints in request order.
func EncodePoints(points []utxo.Outpoint) ([]byte, error) {
	if len(points) > MaxQueryPoints {
		return nil, utxo.ErrEncoding
	}
	data := make([]byte, 0, len(points)*pointSize)
	for _, p := range points {
		data = append(data, p.TxID[:]...)
		data = le.AppendUint32(data, p.Index)
	}
	if !validPoints(data) {
		return nil, utxo.ErrEncoding
	}
	return data, nil
}

// Query returns proofs at one committed tip. The caller must obtain and
// authenticate the signed successor after this read transaction ends.
func (a *Application) Query(ctx context.Context, req *abci.RequestQuery) (*abci.ResponseQuery, error) {
	if req == nil || req.Path != UTXOPath || req.Height < 0 || !req.Prove || !validPoints(req.Data) {
		return &abci.ResponseQuery{Code: 1, Log: "unsupported QNR2 query"}, nil
	}
	out := &abci.ResponseQuery{Key: bytes.Clone(req.Data), ProofOps: &crypto.ProofOps{}}
	err := a.view(func(tx *bolt.Tx, s State) error {
		if s.height < 1 || req.Height != 0 && req.Height != s.height {
			return utxo.ErrHeight
		}
		out.Height = s.height
		for raw := out.Key; len(raw) > 0; raw = raw[pointSize:] {
			if err := ctx.Err(); err != nil {
				return err
			}
			key := append([]byte{'C'}, raw[:pointSize]...)
			value, proof, err := qtree.Prove(tx, key)
			if err != nil {
				return err
			}
			if value == nil {
				out.Value = append(out.Value, 0)
			} else {
				if _, err := decodeCoin(value); err != nil {
					return err
				}
				out.Value = append(out.Value, 1)
				out.Value = append(out.Value, value...)
			}
			out.ProofOps.Ops = append(out.ProofOps.Ops, crypto.ProofOp{Type: proofType, Key: key, Data: proof})
		}
		return nil
	})
	if errors.Is(err, utxo.ErrHeight) || errors.Is(err, utxo.ErrUninitialized) {
		return &abci.ResponseQuery{Code: 1, Log: "requested QNR2 snapshot unavailable"}, nil
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
