package nativelab

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"math"

	"github.com/cometbft/cometbft/libs/log"
	core "github.com/cometbft/cometbft/rpc/core/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/finality"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
)

// History supplies untrusted evidence from a single replica.
type History interface {
	Commit(context.Context, *int64) (*core.ResultCommit, error)
	Block(context.Context, *int64) (*core.ResultBlock, error)
	BlockResults(context.Context, *int64) (*core.ResultBlockResults, error)
}

// Report describes execution at Height. Balances include locked outputs.
// Amounts are decimal strings of atoms. Rewards follow genesis slot order.
type Report struct {
	ledger        *State
	receipts      []string
	Transactions  []string               `json:"transactions"`
	Participation []string               `json:"participation"`
	ChainID       string                 `json:"chain_id"`
	Height        int64                  `json:"height"`
	BlockHash     string                 `json:"block_hash"`
	SuccessorHash string                 `json:"successor_hash"`
	AppHash       string                 `json:"app_hash"`
	ResultsHash   string                 `json:"results_hash"`
	Gross         utxo.Amount            `json:"gross"`
	Burned        utxo.Amount            `json:"burned"`
	Outstanding   utxo.Amount            `json:"outstanding"`
	Issued        map[string]utxo.Amount `json:"issued"`
	Rewards       [4]utxo.Amount         `json:"rewards"`
	Balances      map[string]utxo.Amount `json:"balances"`
}

func (s *State) report(chain sm.State, successor []byte) (*Report, error) {
	t := s.Totals()
	r := &Report{
		ledger:  s,
		ChainID: chain.ChainID, Height: s.height,
		BlockHash: hex.EncodeToString(s.block[:]), SuccessorHash: hex.EncodeToString(successor),
		AppHash: hex.EncodeToString(chain.AppHash), ResultsHash: hex.EncodeToString(chain.LastResultsHash),
		Gross: t.Gross, Burned: t.Burned, Rewards: t.Rewards,
		Balances: make(map[string]utxo.Amount),
		Issued: map[string]utxo.Amount{
			"mining":       t.Issued[issuance.Mining],
			"quiz":         t.Issued[issuance.Quiz],
			"security":     t.Issued[issuance.Security],
			"treasury":     t.Issued[issuance.Treasury],
			"contributors": t.Issued[issuance.Contributors],
			"reserve":      t.Issued[issuance.Reserve],
		},
	}
	for _, coin := range s.coins {
		owner := hex.EncodeToString(coin.Owner[:])
		amount, err := r.Balances[owner].Add(coin.Value)
		if err != nil {
			return nil, err
		}
		r.Balances[owner] = amount
	}
	for _, balance := range r.Balances {
		total, err := r.Outstanding.Add(balance)
		if err != nil {
			return nil, err
		}
		r.Outstanding = total
	}
	if err := s.ledger.Audit(r.Outstanding); err != nil {
		return nil, err
	}
	return r, nil
}

// Commit signatures bind vote bytes, but the supplied address must also
// agree with its slot. Absent votes have a single canonical encoding.
func checkSlots(set *types.ValidatorSet, c *types.Commit) error {
	if c == nil || c.Round < 0 || len(c.Signatures) != set.Size() {
		return errInvalid
	}
	for i, sig := range c.Signatures {
		if err := sig.ValidateBasic(); err != nil {
			return err
		}
		if sig.BlockIDFlag != types.BlockIDFlagAbsent && !bytes.Equal(sig.ValidatorAddress, set.Validators[i].Address) {
			return errInvalid
		}
	}
	return nil
}

// Replay returns no partial report. A signed successor commits to the
// application hash and ordered transaction results of the requested block.
func Replay(ctx context.Context, source History, manifest []byte, height int64) (*Report, error) {
	if source == nil || height < 1 || height == math.MaxInt64 {
		return nil, errInvalid
	}
	doc, err := EngineGenesis(manifest)
	if err != nil {
		return nil, err
	}
	chain, err := sm.MakeGenesisState(doc)
	if err != nil {
		return nil, err
	}
	state, err := New(manifest)
	if err != nil {
		return nil, err
	}
	initial := state.AppHash()
	chain.Version.Consensus.App = AppVersion
	chain.AppHash = initial[:]
	chain.LastResultsHash = sm.TxResultsHash(nil)
	verifier := finality.Verifier{ChainID: doc.ChainID, AppVersion: AppVersion, Validators: chain.Validators}
	// Use only the pinned engine's read-only block validation path.
	executor := sm.NewBlockExecutor(nil, log.NewNopLogger(), nil, nil, sm.EmptyEvidencePool{}, nil)
	var receipts, participation []string
	for h := int64(1); ; h++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		requested := h
		signed, err := source.Commit(ctx, &requested)
		if err != nil {
			return nil, fmt.Errorf("commit %d: %w", h, err)
		}
		got, err := source.Block(ctx, &requested)
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", h, err)
		}
		if signed == nil || got == nil || got.Block == nil || signed.Commit == nil || !got.BlockID.Equals(signed.Commit.BlockID) {
			return nil, fmt.Errorf("missing or inconsistent decision at %d", h)
		}
		b := got.Block
		if err := verifier.VerifyBlock(h, &signed.SignedHeader, b); err != nil {
			return nil, fmt.Errorf("verify block %d: %w", h, err)
		}
		if err := checkSlots(chain.Validators, signed.Commit); err != nil {
			return nil, fmt.Errorf("decision slots %d: %w", h, err)
		}
		if h > 1 {
			if err := checkSlots(chain.Validators, b.LastCommit); err != nil {
				return nil, fmt.Errorf("parent slots %d: %w", h, err)
			}
		} else if b.LastCommit.Height != 0 || b.LastCommit.Round != 0 || !b.LastCommit.BlockID.IsZero() {
			return nil, errInvalid
		}
		if err := executor.ValidateBlock(chain, b); err != nil {
			return nil, fmt.Errorf("validate block %d: %w", h, err)
		}
		if h == height+1 {
			report, err := state.report(chain, b.Hash())
			if err != nil {
				return nil, err
			}
			report.receipts = receipts
			report.Transactions, report.Participation = append([]string{}, receipts...), participation
			return report, nil
		}
		input := Block{Height: h, Time: b.Time, Hash: utxo.Hash(b.Hash()), Transactions: b.Txs.ToSliceOfBytes()}
		for i, sig := range b.LastCommit.Signatures {
			val := chain.Validators.Validators[i]
			input.Votes = append(input.Votes, issuance.Vote{Address: [20]byte(val.Address), Power: val.VotingPower, Flag: sig.BlockIDFlag})
		}
		state, err = state.Apply(input)
		if err != nil {
			return nil, fmt.Errorf("execute block %d: %w", h, err)
		}
		meta, err := source.BlockResults(ctx, &requested)
		if err != nil {
			return nil, fmt.Errorf("results %d: %w", h, err)
		}
		hash := state.AppHash()
		if meta == nil || meta.Height != h || !bytes.Equal(meta.AppHash, hash[:]) || len(meta.FinalizeBlockEvents) != 0 || len(meta.ValidatorUpdates) != 0 || meta.ConsensusParamUpdates != nil {
			return nil, fmt.Errorf("inconsistent execution at %d", h)
		}
		results, err := finality.ResultCommitment(len(b.Txs), meta.TxsResults)
		if err != nil {
			return nil, fmt.Errorf("results %d: %w", h, err)
		}
		if h == height {
			receipts = make([]string, 0, len(b.Txs))
			participation = make([]string, 0, len(b.LastCommit.Signatures))
			for _, vote := range b.LastCommit.Signatures {
				switch vote.BlockIDFlag {
				case types.BlockIDFlagAbsent:
					participation = append(participation, "absent")
				case types.BlockIDFlagCommit:
					participation = append(participation, "commit")
				case types.BlockIDFlagNil:
					participation = append(participation, "nil")
				default:
					return nil, errInvalid
				}
			}
			for _, tx := range b.Txs {
				receipts = append(receipts, hex.EncodeToString(tx.Hash()))
			}
		}
		chain.LastBlockHeight, chain.LastBlockID, chain.LastBlockTime = h, got.BlockID, b.Time
		chain.LastValidators = chain.Validators
		chain.AppHash, chain.LastResultsHash = hash[:], results
	}
}
