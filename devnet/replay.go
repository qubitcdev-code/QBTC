package devnet

import (
	"bytes"
	"context"
	"fmt"
	"math"

	rpc "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

// ReplayReport contains the authenticated execution state and transactions at
// the requested height. The signed successor commits the application and result hashes.
type ReplayReport struct {
	State        utxo.Snapshot
	ResultsHash  []byte
	Transactions types.Txs
	// PreviousOutputs is populated only by ReplayWithInputs, before the target block executes.
	PreviousOutputs map[utxo.Outpoint]utxo.Output
}

// Replay checks the fixed validator set and re-executes blocks from genesis
// through last. ledgerPath must point to a fresh scratch database.
func Replay(ctx context.Context, client *rpc.HTTP, manifest *genesis.Manifest, ledgerPath string, last int64) (ReplayReport, error) {
	return replay(ctx, client, manifest, ledgerPath, last, false, nil)
}

// ReplayWithInputs also retains the pre-block outputs for historical receipts.
func ReplayWithInputs(ctx context.Context, client *rpc.HTTP, manifest *genesis.Manifest, ledgerPath string, last int64) (ReplayReport, error) {
	return replay(ctx, client, manifest, ledgerPath, last, true, nil)
}

// VerifiedBlock is an executed block anchored by its signed successor.
type VerifiedBlock struct {
	Height        int64
	Hash, AppHash utxo.Hash
	ResultsHash   []byte
	Transactions  types.Txs
}

// ReplayBlocks visits authenticated blocks in ascending order. The visitor must
// treat its arguments as read-only and discard partial history on replay error.
func ReplayBlocks(ctx context.Context, client *rpc.HTTP, manifest *genesis.Manifest, ledgerPath string, last int64, visit func(VerifiedBlock) error) (ReplayReport, error) {
	return replay(ctx, client, manifest, ledgerPath, last, false, visit)
}

func replay(ctx context.Context, client *rpc.HTTP, manifest *genesis.Manifest, ledgerPath string, last int64, withInputs bool, visit func(VerifiedBlock) error) (ReplayReport, error) {
	var previousOutputs map[utxo.Outpoint]utxo.Output
	if last < 1 || last == math.MaxInt64 {
		return ReplayReport{}, fmt.Errorf("execution height must be positive and have a signed successor")
	}
	verifier := NewVerifier(manifest)
	configuration := manifest.LedgerGenesis()
	ledger, err := utxo.Open(ledgerPath, configuration)
	if err != nil {
		return ReplayReport{}, err
	}
	defer ledger.Close()
	appHash, err := ledger.InitChain(configuration)
	if err != nil {
		return ReplayReport{}, err
	}
	var previousID types.BlockID
	var lastTransactions types.Txs
	// CometBFT's height-zero handshake starts from its empty Merkle root.
	resultsHash, err := ResultCommitment(0, nil)
	if err != nil {
		return ReplayReport{}, err
	}
	for height := int64(1); ; height++ {
		signed, err := client.Commit(ctx, &height)
		if err != nil {
			return ReplayReport{}, fmt.Errorf("read commit at height %d: %w", height, err)
		}
		got, err := client.Block(ctx, &height)
		if err != nil {
			return ReplayReport{}, fmt.Errorf("read block at height %d: %w", height, err)
		}
		if err := verifier.VerifyBlock(height, &signed.SignedHeader, got.Block); err != nil {
			return ReplayReport{}, fmt.Errorf("verify height %d: %w", height, err)
		}
		if !got.BlockID.Equals(signed.Commit.BlockID) || !signed.Header.LastBlockID.Equals(previousID) ||
			!bytes.Equal(signed.Header.AppHash, appHash[:]) || !bytes.Equal(signed.Header.LastResultsHash, resultsHash) {
			return ReplayReport{}, fmt.Errorf("height %d anchor mismatch: block ID=%t, parent=%t, app=%x want %x, results=%x want %x",
				height, got.BlockID.Equals(signed.Commit.BlockID), signed.Header.LastBlockID.Equals(previousID),
				signed.Header.AppHash, appHash, signed.Header.LastResultsHash, resultsHash)
		}
		if visit != nil && height > 1 {
			if err := visit(VerifiedBlock{
				Height: height - 1, Hash: utxo.Hash(previousID.Hash), AppHash: appHash,
				ResultsHash: resultsHash, Transactions: lastTransactions,
			}); err != nil {
				return ReplayReport{}, fmt.Errorf("visit height %d: %w", height-1, err)
			}
		}
		if height == last+1 {
			break
		}
		previousID = signed.Commit.BlockID
		lastTransactions = got.Block.Txs
		if withInputs && height == last {
			before, err := ledger.Snapshot()
			if err != nil {
				return ReplayReport{}, err
			}
			previousOutputs = before.UTXOs
		}
		result, err := ledger.CommitBlock(utxo.Block{
			Height: uint64(height), Hash: utxo.Hash(previousID.Hash), Transactions: lastTransactions.ToSliceOfBytes(),
		})
		if err != nil {
			return ReplayReport{}, fmt.Errorf("replay height %d: %w", height, err)
		}
		results, err := client.BlockResults(ctx, &height)
		if err != nil {
			return ReplayReport{}, fmt.Errorf("read results at height %d: %w", height, err)
		}
		if results.Height != height || len(results.FinalizeBlockEvents) != 0 || len(results.ValidatorUpdates) != 0 ||
			results.ConsensusParamUpdates != nil || !bytes.Equal(results.AppHash, result.AppHash[:]) {
			return ReplayReport{}, fmt.Errorf("unexpected finalize metadata at height %d", height)
		}
		resultsHash, err = ResultCommitment(len(lastTransactions), results.TxsResults)
		if err != nil {
			return ReplayReport{}, fmt.Errorf("check results at height %d: %w", height, err)
		}
		appHash = result.AppHash
	}
	state, err := ledger.Snapshot()
	if err != nil {
		return ReplayReport{}, err
	}
	return ReplayReport{State: state, ResultsHash: resultsHash, Transactions: lastTransactions, PreviousOutputs: previousOutputs}, nil
}
