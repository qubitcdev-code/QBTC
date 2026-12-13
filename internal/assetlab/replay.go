package assetlab

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"

	core "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

// History is the read-only portion of the engine RPC used for replay.
type History interface {
	Commit(context.Context, *int64) (*core.ResultCommit, error)
	Block(context.Context, *int64) (*core.ResultBlock, error)
	BlockResults(context.Context, *int64) (*core.ResultBlockResults, error)
}

// Report describes execution at Height, authenticated by the next signed block.
// Voters lists block votes in validator slot order from the signed successor.
// Amounts marshal as exact decimal strings. Only live owners appear in Owners.
type Report struct {
	ledger       *State
	ChainID      string                 `json:"chain_id"`
	Height       int64                  `json:"height"`
	BlockHash    string                 `json:"block_hash"`
	AppHash      string                 `json:"app_hash"`
	ResultsHash  string                 `json:"results_hash"`
	Voters       []string               `json:"voters"`
	NativeSupply utxo.Amount            `json:"native_supply"`
	Burned       utxo.Amount            `json:"burned"`
	Assets       map[string]utxo.Amount `json:"assets"`
	Owners       map[string]*Balances   `json:"owners"`
	Transactions []Receipt              `json:"transactions"`
}

type Balances struct {
	Native utxo.Amount            `json:"native"`
	Assets map[string]utxo.Amount `json:"assets"`
}

type Receipt struct {
	TransportHash string      `json:"transport_hash"`
	Height        int64       `json:"height"`
	Index         int         `json:"index"`
	ID            string      `json:"id"`
	Fee           utxo.Amount `json:"fee"`
}

// The address field lies outside the signed precommit bytes. Bind each
// non-absent vote to the same trusted slot used to verify its signature.
func checkVoteAddresses(set *types.ValidatorSet, commit *types.Commit) error {
	if len(commit.Signatures) != set.Size() {
		return errors.New("unexpected validator slot count")
	}
	for i, vote := range commit.Signatures {
		if vote.BlockIDFlag != types.BlockIDFlagAbsent && !bytes.Equal(vote.ValidatorAddress, set.Validators[i].Address) {
			return fmt.Errorf("validator address mismatch at height %d slot %d", commit.Height, i)
		}
	}
	return nil
}

// Replay withholds all output until a signed successor authenticates execution.
func Replay(ctx context.Context, client History, m *Manifest, last int64) (*Report, error) {
	if client == nil || m == nil || last < 1 || last == math.MaxInt64 {
		return nil, errors.New("expected history, trusted genesis and positive height with successor")
	}
	doc := m.CometGenesis()
	var validators []*types.Validator
	for _, v := range doc.Validators {
		validators = append(validators, types.NewValidator(v.PubKey, v.Power))
	}
	verifier := finality.Verifier{ChainID: doc.ChainID, AppVersion: Schema, Validators: types.NewValidatorSet(validators)}
	s, err := New(m.NetworkID(), m.Allocations())
	if err != nil {
		return nil, err
	}
	report := &Report{ChainID: doc.ChainID, Height: last, Transactions: []Receipt{}}
	results, err := finality.ResultCommitment(0, nil)
	if err != nil {
		return nil, err
	}
	consensusHash := doc.ConsensusParams.Hash()
	var previous types.BlockID
	for h := int64(1); ; h++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		signed, err := client.Commit(ctx, &h)
		if err != nil {
			return nil, fmt.Errorf("commit %d: %w", h, err)
		}
		got, err := client.Block(ctx, &h)
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", h, err)
		}
		if signed == nil || got == nil {
			return nil, fmt.Errorf("missing block or commit at %d", h)
		}
		if err = verifier.VerifyBlock(h, &signed.SignedHeader, got.Block); err != nil {
			return nil, fmt.Errorf("verify block %d: %w", h, err)
		}
		if err := checkVoteAddresses(verifier.Validators, signed.Commit); err != nil {
			return nil, err
		}
		app := s.AppHash()
		if !bytes.Equal(signed.Header.ConsensusHash, consensusHash) || !got.BlockID.Equals(signed.Commit.BlockID) || !signed.Header.LastBlockID.Equals(previous) ||
			!bytes.Equal(signed.Header.AppHash, app[:]) || !bytes.Equal(signed.Header.LastResultsHash, results) {
			return nil, fmt.Errorf("block %d does not authenticate the preceding execution", h)
		}
		if h > 1 {
			// The embedded commit may have a different set of absent votes than the RPC commit.
			if err = verifier.Validators.VerifyCommit(doc.ChainID, previous, h-1, got.Block.LastCommit); err != nil {
				return nil, fmt.Errorf("parent commit at %d: %w", h, err)
			}
			if err := checkVoteAddresses(verifier.Validators, got.Block.LastCommit); err != nil {
				return nil, err
			}
		}
		if h == last+1 {
			for _, vote := range got.Block.LastCommit.Signatures {
				if vote.BlockIDFlag == types.BlockIDFlagCommit {
					report.Voters = append(report.Voters, hex.EncodeToString(vote.ValidatorAddress))
				}
			}
			report.BlockHash = hex.EncodeToString(previous.Hash)
			report.AppHash = hex.EncodeToString(app[:])
			report.ResultsHash = hex.EncodeToString(results)
			if err = report.balances(s); err != nil {
				return nil, err
			}
			report.ledger = s
			return report, nil
		}
		previous = got.BlockID
		txs := got.Block.Txs.ToSliceOfBytes()
		if err = s.ApplyBlock(uint64(h), txs); err != nil {
			return nil, fmt.Errorf("execute block %d: %w", h, err)
		}
		metadata, err := client.BlockResults(ctx, &h)
		if err != nil {
			return nil, fmt.Errorf("results %d: %w", h, err)
		}
		next := s.AppHash()
		if metadata == nil || metadata.Height != h || len(metadata.FinalizeBlockEvents) != 0 || len(metadata.ValidatorUpdates) != 0 ||
			metadata.ConsensusParamUpdates != nil || !bytes.Equal(metadata.AppHash, next[:]) {
			return nil, fmt.Errorf("unexpected execution metadata at %d", h)
		}
		results, err = finality.ResultCommitment(len(txs), metadata.TxsResults)
		if err != nil {
			return nil, fmt.Errorf("results %d: %w", h, err)
		}
		for index, raw := range txs {
			tx, err := Decode(raw)
			if err != nil {
				return nil, err
			}
			report.Transactions = append(report.Transactions, Receipt{TransportHash: hex.EncodeToString(types.Tx(raw).Hash()), Height: h, Index: index, ID: hex.EncodeToString(tx.ID[:]), Fee: tx.Fee})
		}
	}
}

func (r *Report) balances(s *State) error {
	if err := s.Validate(); err != nil {
		return err
	}
	r.NativeSupply, r.Burned = s.GenesisSupply, s.Burned
	r.Assets = make(map[string]utxo.Amount, len(s.Assets))
	r.Owners = map[string]*Balances{}
	for asset, supply := range s.Assets {
		r.Assets[hex.EncodeToString(asset[:])] = supply
	}
	for _, out := range s.Outputs {
		id := hex.EncodeToString(out.Owner[:])
		owner := r.Owners[id]
		if owner == nil {
			owner = &Balances{Assets: map[string]utxo.Amount{}}
			r.Owners[id] = owner
		}
		var err error
		if out.Asset == (utxo.Hash{}) {
			owner.Native, err = owner.Native.Add(out.Amount)
		} else {
			asset := hex.EncodeToString(out.Asset[:])
			owner.Assets[asset], err = owner.Assets[asset].Add(out.Amount)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Plan selects inputs from the exact state authenticated by Replay.
func (r *Report) Plan(owner utxo.Hash, request Body) (Body, error) {
	if r == nil || r.ledger == nil {
		return Body{}, errors.New("a locally replayed report is required")
	}
	return r.ledger.Plan(owner, request)
}
