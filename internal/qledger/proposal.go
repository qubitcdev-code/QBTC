package qledger

import (
	"context"
	"slices"

	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

// OpenFairApplication opts into local proposal scheduling only. The policy
// is neither persisted nor consulted when checking or executing a decision.
func OpenFairApplication(path string, engineGenesis []byte) (*Application, error) {
	a, err := OpenApplication(path, engineGenesis)
	if err != nil {
		return nil, err
	}
	a.fair = true
	return a, nil
}

type pricedSpend struct {
	raw []byte
	fee utxo.Amount
}

// fairProposal returns nil to use the normal ordered trial. Only a full
// block of independent, equal-size spends can bypass the trial overlay.
func fairProposal(ctx context.Context, tx *bolt.Tx, parent State, candidates [][]byte, budget int64) ([][]byte, error) {
	const capacity = utxo.MaxBlockInputs
	const fifo = capacity / 2
	if len(candidates) <= capacity || len(candidates[0]) > utxo.MaxBlockTxBytes/capacity ||
		types.ComputeProtoSizeForTxs([]types.Tx{candidates[0]}) > budget/capacity {
		return nil, nil
	}

	spent := make(map[utxo.Outpoint]bool)
	created := make(map[utxo.Hash]bool)
	lookup := func(p utxo.Outpoint) (Coin, error) {
		if spent[p] {
			return Coin{}, utxo.ErrInput
		}
		raw, err := parent.get(tx, coinKey(p))
		if err != nil {
			return Coin{}, err
		}
		return decodeCoin(raw)
	}
	spend := func(p utxo.Outpoint) { spent[p] = true }
	create := func(id utxo.Hash, out []Coin) error {
		if len(out) != 1 || created[id] {
			return utxo.ErrOutpoint
		}
		if v, err := parent.get(tx, idKey(id)); err != nil || v != nil {
			return utxo.ErrOutpoint
		}
		// Match the ordered trial's checks for this single output.
		if v, err := parent.get(tx, coinKey(utxo.Outpoint{TxID: id})); err != nil || v != nil {
			return utxo.ErrOutpoint
		}
		created[id] = true
		return nil
	}

	var prefix []pricedSpend
	for _, raw := range candidates[:min(len(candidates), capacity+fifo)] {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(raw) != len(candidates[0]) {
			break
		}
		remaining := 1
		fee, err := transfer(raw, parent.network, parent.height+1, &remaining, lookup, spend, create)
		if err != nil {
			break
		}
		prefix = append(prefix, pricedSpend{raw, fee})
	}
	if len(prefix) <= capacity {
		return nil, nil
	}
	slices.SortStableFunc(prefix[fifo:], func(a, b pricedSpend) int {
		return b.fee.Cmp(a.fee)
	})
	out := make([][]byte, capacity)
	for i := range out {
		out[i] = prefix[i].raw
	}
	return out, nil
}
