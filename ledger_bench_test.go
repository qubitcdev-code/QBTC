package utxo

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func BenchmarkLedgerScaling(b *testing.B) {
	for _, count := range []int{1_000, 10_000, 100_000} {
		b.Run(fmt.Sprintf("UTXOs_%d", count), func(b *testing.B) {
			signer := fixtureKey(1)
			allocation := signer.output(AmountFromUint64(uint64(count + 1)))
			genesis := Genesis{NetworkID: Hash{0x51}, Allocations: []Output{allocation}}
			previous := signer.output(AmountFromUint64(2))
			background := signer.output(AmountFromUint64(1))
			input := benchmarkOutpoint(0)
			outputs := make(map[Outpoint]Output, count)
			for index := range count {
				outputs[benchmarkOutpoint(uint64(index))] = background
			}
			outputs[input] = previous
			state := State{Initialized: true, NetworkID: genesis.NetworkID, GenesisSupply: allocation.Amount, Height: 1,
				LastBlockHash: Hash{1}}
			state.AppHash = stateHash(state, outputs)

			transfer := func(b *testing.B, spend Outpoint) []byte {
				b.Helper()
				body := Body{NetworkID: genesis.NetworkID, Inputs: []Outpoint{spend}, Outputs: []Output{previous}}
				return signed(b, body, []Output{previous}, []testKey{signer}, SpendContext, false)
			}
			b.Run("StateHash", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if stateHash(state, outputs) != state.AppHash {
						b.Fatal("state hash changed for the same snapshot")
					}
				}
			})
			b.Run("CheckTransaction", func(b *testing.B) {
				ledger := seedBenchmarkLedger(b, genesis, state, outputs)
				raw := transfer(b, input)
				b.ReportAllocs()
				for b.Loop() {
					if err := ledger.CheckTransaction(raw); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("PrepareProposal", func(b *testing.B) {
				ledger := seedBenchmarkLedger(b, genesis, state, outputs)
				candidates := [][]byte{transfer(b, input)}
				b.ReportAllocs()
				for b.Loop() {
					proposal, err := ledger.PrepareProposal(candidates, MaxBlockTxBytes)
					if err != nil || len(proposal) != 1 || !bytes.Equal(proposal[0], candidates[0]) {
						b.Fatalf("selected %d transactions, error %v", len(proposal), err)
					}
				}
			})
			b.Run("PreviewBlock", func(b *testing.B) {
				ledger := seedBenchmarkLedger(b, genesis, state, outputs)
				block := Block{Height: state.Height + 1, Hash: Hash{2}, Transactions: [][]byte{transfer(b, input)}}
				b.ReportAllocs()
				for b.Loop() {
					result, err := ledger.PreviewBlock(block)
					if err != nil || result.TransactionCount != 1 {
						b.Fatalf("preview result %+v, error %v", result, err)
					}
				}
			})
			b.Run("CommitBlock", func(b *testing.B) {
				ledger := seedBenchmarkLedger(b, genesis, state, outputs)
				spend := input
				height := state.Height + 1
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					raw := transfer(b, spend)
					id, _, err := TransactionIDs(raw)
					if err != nil {
						b.Fatal(err)
					}
					block := Block{Height: height, Hash: benchmarkOutpoint(height).TxID, Transactions: [][]byte{raw}}
					b.StartTimer()
					result, err := ledger.CommitBlock(block)
					if err != nil || result.TransactionCount != 1 {
						b.Fatalf("commit result %+v, error %v", result, err)
					}
					height++
					spend = Outpoint{TxID: id}
				}
			})
		})
	}
}

func benchmarkOutpoint(index uint64) Outpoint {
	var preimage [8]byte
	binary.LittleEndian.PutUint64(preimage[:], index)
	return Outpoint{TxID: sha256.Sum256(preimage[:])}
}

func seedBenchmarkLedger(b *testing.B, genesis Genesis, state State, outputs map[Outpoint]Output) *Ledger {
	b.Helper()
	path := filepath.Join(b.TempDir(), "ledger.db")
	seed, err := Open(path, genesis)
	if err != nil {
		b.Fatal(err)
	}
	// Seed a synthetic checkpoint with the real record encoding and a fixed
	// insertion order. Timed operations use the normal ledger entry points.
	keys := make([]Outpoint, 0, len(outputs))
	for key := range outputs {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b Outpoint) int { return bytes.Compare(a.TxID[:], b.TxID[:]) })
	writeErr := seed.update(func(tx *bolt.Tx) error {
		store, err := tx.CreateBucket(ledgerBucket)
		if err != nil {
			return err
		}
		for _, key := range keys {
			if err := store.Put(appendOutpoint(nil, key), appendOutput(nil, outputs[key])); err != nil {
				return err
			}
		}
		return seed.writeMetadata(store, metadata{State: state})
	})
	closeErr := seed.Close()
	if writeErr != nil {
		b.Fatal(writeErr)
	}
	if closeErr != nil {
		b.Fatal(closeErr)
	}
	ledger, err := Open(path, genesis)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := ledger.Close(); err != nil {
			b.Error(err)
		}
	})
	return ledger
}
