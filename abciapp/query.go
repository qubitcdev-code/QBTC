package abciapp

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"

	abci "github.com/cometbft/cometbft/abci/types"
)

// StatePath returns the latest committed snapshot as diagnostic JSON.
const StatePath = "/state"

// StateSnapshot is the diagnostic representation of committed UTXOs.
type StateSnapshot struct {
	NetworkID       string         `json:"network_id"`
	ExecutionHeight uint64         `json:"execution_height"`
	AppHash         string         `json:"app_hash"`
	GenesisSupply   string         `json:"genesis_supply"`
	BurnedFees      string         `json:"burned_fees"`
	UTXOs           []OutputRecord `json:"utxos"`
}

// OutputRecord is a diagnostic UTXO with hex identifiers and a decimal amount.
type OutputRecord struct {
	TxID          string `json:"tx_id"`
	Index         uint32 `json:"index"`
	Amount        string `json:"amount"`
	ConditionType uint8  `json:"condition_type"`
	OwnerID       string `json:"owner_id"`
}

// Query returns a complete committed snapshot suitable for diagnostics.
func (a *Application) Query(_ context.Context, req *abci.RequestQuery) (*abci.ResponseQuery, error) {
	if req.Path != StatePath || req.Prove || len(req.Data) != 0 {
		return &abci.ResponseQuery{Code: rejected, Log: "unsupported state query"}, nil
	}
	state, err := a.ledger.Snapshot()
	if err != nil {
		return nil, err
	}
	if req.Height != 0 && req.Height != int64(state.Height) {
		return &abci.ResponseQuery{Code: rejected, Log: "only the latest committed snapshot is available"}, nil
	}
	snapshot := StateSnapshot{
		NetworkID:       hex.EncodeToString(state.NetworkID[:]),
		ExecutionHeight: state.Height,
		AppHash:         hex.EncodeToString(state.AppHash[:]),
		GenesisSupply:   strconv.FormatUint(state.GenesisSupply, 10),
		BurnedFees:      strconv.FormatUint(state.BurnedFees, 10),
		UTXOs:           make([]OutputRecord, 0, len(state.UTXOs)),
	}
	for outpoint, output := range state.UTXOs {
		snapshot.UTXOs = append(snapshot.UTXOs, OutputRecord{
			TxID:          hex.EncodeToString(outpoint.TxID[:]),
			Index:         outpoint.Index,
			Amount:        strconv.FormatUint(output.Amount, 10),
			ConditionType: output.ConditionType,
			OwnerID:       hex.EncodeToString(output.OwnerID[:]),
		})
	}
	slices.SortFunc(snapshot.UTXOs, func(a, b OutputRecord) int {
		switch {
		case a.TxID < b.TxID || (a.TxID == b.TxID && a.Index < b.Index):
			return -1
		case a.TxID == b.TxID && a.Index == b.Index:
			return 0
		default:
			return 1
		}
	})
	value, err := json.Marshal(snapshot)
	return &abci.ResponseQuery{Height: int64(state.Height), Value: value}, err
}
