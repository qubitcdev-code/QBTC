package utxo

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	bolt "go.etcd.io/bbolt"
)

var (
	ErrGenesis          = errors.New("invalid or inconsistent genesis")
	ErrUninitialized    = errors.New("ledger is not initialized")
	ErrHeight           = errors.New("noncontiguous or unsupported execution height")
	ErrConflictingBlock = errors.New("conflicting replay at the durable height")
)

// Genesis is the network ID and ordered allocations of an already validated manifest.
type Genesis struct {
	NetworkID   Hash
	Allocations []Output
}

// Block is an ordered batch of transactions with a caller-supplied decided block hash.
type Block struct {
	Height       uint64
	Hash         Hash
	Transactions [][]byte
}

// State describes the durable application state. Initialized is independent of height.
type State struct {
	Initialized      bool
	NetworkID        Hash
	GenesisSupply    uint64
	BurnedFees       uint64
	Height           uint64
	AppHash          Hash
	LastBlockHash    Hash
	TransactionCount uint32
}

// Snapshot contains a copy of the durable metadata and the complete live UTXO set.
type Snapshot struct {
	State
	UTXOs map[Outpoint]Output
}

// BlockResult records the application commitment and number of successful
// transactions. Each success has the same fields under protocol section 9.1.
type BlockResult struct {
	AppHash          Hash
	TransactionCount uint32
}

// CheckTransaction validates one transaction against committed outputs.
func (l *Ledger) CheckTransaction(raw []byte) error {
	return l.viewInitialized(func(store *bolt.Bucket, state State) error {
		return newExecution(store, state).apply(raw)
	})
}

// PrepareProposal selects valid transactions in candidate order. The caller
// supplies the engine's remaining transaction-byte budget.
func (l *Ledger) PrepareProposal(candidates [][]byte, engineTxBytes uint64) ([][]byte, error) {
	budget := int(min(engineTxBytes, MaxBlockTxBytes))
	var selected [][]byte
	err := l.viewInitialized(func(store *bolt.Bucket, state State) error {
		candidate := newExecution(store, state)
		for _, raw := range candidates {
			if candidate.inputs == MaxBlockInputs || candidate.bytes == budget {
				break
			}
			if len(raw) > budget-candidate.bytes {
				continue
			}
			err := candidate.apply(raw)
			if errors.Is(err, errStorage) {
				return err
			}
			if err == nil {
				selected = append(selected, bytes.Clone(raw))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return selected, nil
}

// ValidateProposal evaluates the full ordered batch without committing it.
func (l *Ledger) ValidateProposal(height uint64, transactions [][]byte) (BlockResult, error) {
	if err := checkBlockSize(transactions); err != nil {
		return BlockResult{}, err
	}
	var result BlockResult
	err := l.viewInitialized(func(store *bolt.Bucket, state State) error {
		outputs, err := readOutputs(store)
		if err != nil {
			return err
		}
		result, err = newExecution(store, state).execute(height, transactions, outputs)
		return err
	})
	return result, err
}

// PreviewBlock computes a decided block's result without changing durable state.
// It also validates exact replay of the latest durable block.
func (l *Ledger) PreviewBlock(block Block) (BlockResult, error) {
	var result BlockResult
	err := l.view(func(tx *bolt.Tx) error {
		store := tx.Bucket(ledgerBucket)
		current, err := l.readMetadata(store)
		if err != nil {
			return err
		}
		if _, err := checkDecidedBlock(current, block); err != nil {
			return err
		}
		if block.Height == current.Height {
			result = current.blockResult()
			return nil
		}
		outputs, err := readOutputs(store)
		if err != nil {
			return err
		}
		result, err = newExecution(store, current.State).execute(block.Height, block.Transactions, outputs)
		return err
	})
	return result, err
}

// CommitBlock durably applies the next decided block. Replaying the latest
// height with the exact same hash and transaction bytes returns its saved result.
func (l *Ledger) CommitBlock(block Block) (BlockResult, error) {
	var result BlockResult
	err := l.update(func(tx *bolt.Tx) error {
		store := tx.Bucket(ledgerBucket)
		current, err := l.readMetadata(store)
		if err != nil {
			return err
		}
		dataHash, err := checkDecidedBlock(current, block)
		if err != nil {
			return err
		}
		if block.Height == current.Height {
			result = current.blockResult()
			return errAlreadyDurable
		}

		outputs, err := readOutputs(store)
		if err != nil {
			return err
		}
		candidate := newExecution(store, current.State)
		result, err = candidate.execute(block.Height, block.Transactions, outputs)
		if err != nil {
			return err
		}
		current.State = candidate.state
		current.LastBlockHash = block.Hash
		current.LastDataHash = dataHash
		if err := writeOutputs(store, candidate.changes); err != nil {
			return err
		}
		return l.writeMetadata(store, current)
	})
	if err != nil && !errors.Is(err, errAlreadyDurable) {
		return BlockResult{}, err
	}
	return result, nil
}

func checkDecidedBlock(current metadata, block Block) (Hash, error) {
	if !current.Initialized {
		return Hash{}, ErrUninitialized
	}
	if block.Height == 0 || block.Height > math.MaxInt64 ||
		(block.Height != current.Height && block.Height != current.Height+1) {
		return Hash{}, ErrHeight
	}
	if err := checkBlockSize(block.Transactions); err != nil {
		return Hash{}, err
	}
	dataHash := hashBlockTransactions(block.Transactions)
	if block.Height == current.Height && (block.Hash != current.LastBlockHash || dataHash != current.LastDataHash) {
		return Hash{}, ErrConflictingBlock
	}
	return dataHash, nil
}

func (s State) blockResult() BlockResult {
	return BlockResult{AppHash: s.AppHash, TransactionCount: s.TransactionCount}
}

type execution struct {
	state   State
	store   *bolt.Bucket
	changes map[Outpoint]Output // A zero amount marks an output spent in this execution.
	seen    map[Hash]struct{}
	bytes   int
	inputs  int
}

func newExecution(store *bolt.Bucket, state State) *execution {
	return &execution{
		store: store, state: state, changes: make(map[Outpoint]Output), seen: make(map[Hash]struct{}),
	}
}

func (e *execution) output(outpoint Outpoint) (Output, bool, error) {
	if output, changed := e.changes[outpoint]; changed {
		return output, output.Amount != 0, nil
	}
	return lookupOutput(e.store, outpoint)
}

func (e *execution) execute(height uint64, transactions [][]byte, outputs map[Outpoint]Output) (BlockResult, error) {
	if height == 0 || height > math.MaxInt64 || height != e.state.Height+1 {
		return BlockResult{}, ErrHeight
	}
	for index, raw := range transactions {
		if err := e.apply(raw); err != nil {
			return BlockResult{}, fmt.Errorf("transaction %d: %w", index, err)
		}
	}
	e.state.Height = height
	e.state.TransactionCount = uint32(len(transactions))
	for outpoint, output := range e.changes {
		if output.Amount == 0 {
			delete(outputs, outpoint)
		} else {
			outputs[outpoint] = output
		}
	}
	e.state.AppHash = stateHash(e.state, outputs)
	return e.state.blockResult(), nil
}

func (e *execution) apply(raw []byte) error {
	if len(raw) > MaxBlockTxBytes-e.bytes {
		return ErrBlockLimit
	}
	tx, body, err := decodeTransaction(raw)
	if err != nil {
		return err
	}
	if len(tx.Inputs) > MaxBlockInputs-e.inputs {
		return ErrBlockLimit
	}
	if tx.NetworkID != e.state.NetworkID {
		return ErrNetwork
	}
	id := taggedHash("QBTC/TXID/v1\x00", body)
	if _, duplicate := e.seen[id]; duplicate {
		return ErrOutpoint
	}

	var outputSum uint64
	for index, output := range tx.Outputs {
		_, exists, err := e.output(Outpoint{TxID: id, Index: uint32(index)})
		if err != nil {
			return err
		}
		if exists {
			return ErrOutpoint
		}
		outputSum, err = addOutputAmount(outputSum, output)
		if err != nil {
			return err
		}
	}

	previous := make([]Output, len(tx.Inputs))
	inputs := make(map[Outpoint]struct{}, len(tx.Inputs))
	var inputSum uint64
	for index, input := range tx.Inputs {
		output, exists, err := e.output(input)
		if err != nil {
			return err
		}
		_, duplicate := inputs[input]
		if !exists || duplicate {
			return fmt.Errorf("input %d: %w", index, ErrInput)
		}
		inputs[input] = struct{}{}
		previous[index] = output
		inputSum, err = addOutputAmount(inputSum, output)
		if err != nil {
			return err
		}
	}
	if outputSum > inputSum {
		return ErrAmount
	}
	burned, err := addAmount(e.state.BurnedFees, inputSum-outputSum)
	if err != nil || burned > e.state.GenesisSupply {
		return ErrAmount
	}
	for index, output := range previous {
		witness := &tx.Witnesses[index]
		var publicKey mldsa65.PublicKey
		if OwnerID(witness.PublicKey) != output.OwnerID ||
			publicKey.UnmarshalBinary(witness.PublicKey[:]) != nil ||
			!mldsa65.Verify(&publicKey, spendMessage(body, uint32(index), output), []byte(SpendContext), witness.Signature[:]) {
			return fmt.Errorf("input %d: %w", index, ErrAuthorization)
		}
	}

	for _, input := range tx.Inputs {
		e.changes[input] = Output{}
	}
	for index, output := range tx.Outputs {
		e.changes[Outpoint{TxID: id, Index: uint32(index)}] = output
	}
	e.state.BurnedFees = burned
	e.seen[id] = struct{}{}
	e.bytes += len(raw)
	e.inputs += len(tx.Inputs)
	return nil
}

func addOutputAmount(total uint64, output Output) (uint64, error) {
	if output.ConditionType != ConditionMLDSA65 || output.Amount == 0 {
		return 0, ErrAmount
	}
	return addAmount(total, output.Amount)
}

func addAmount(total, amount uint64) (uint64, error) {
	if total > MaxMoney || amount > MaxMoney-total {
		return 0, ErrAmount
	}
	return total + amount, nil
}

func stateHash(state State, outputs map[Outpoint]Output) Hash {
	digest := sha256.New()
	digest.Write([]byte("QBTC/STATE/v1\x00"))
	digest.Write(state.NetworkID[:])
	header := binary.LittleEndian.AppendUint64(nil, state.Height)
	header = binary.LittleEndian.AppendUint64(header, state.BurnedFees)
	header = binary.LittleEndian.AppendUint64(header, uint64(len(outputs)))
	digest.Write(header)

	outpoints := make([]Outpoint, 0, len(outputs))
	for outpoint := range outputs {
		outpoints = append(outpoints, outpoint)
	}
	slices.SortFunc(outpoints, func(a, b Outpoint) int {
		if order := bytes.Compare(a.TxID[:], b.TxID[:]); order != 0 {
			return order
		}
		if a.Index < b.Index {
			return -1
		}
		if a.Index > b.Index {
			return 1
		}
		return 0
	})
	var record [inputSize + outputSize]byte
	for _, outpoint := range outpoints {
		raw := appendOutpoint(record[:0], outpoint)
		raw = appendOutput(raw, outputs[outpoint])
		digest.Write(raw)
	}
	return Hash(digest.Sum(nil))
}

func checkBlockSize(transactions [][]byte) error {
	if len(transactions) > MaxBlockInputs {
		return ErrBlockLimit
	}
	total := 0
	for _, raw := range transactions {
		if len(raw) > MaxBlockTxBytes-total {
			return ErrBlockLimit
		}
		total += len(raw)
	}
	return nil
}

// hashBlockTransactions binds the exact ordered bytes of a size-checked batch to a replay.
func hashBlockTransactions(transactions [][]byte) Hash {
	digest := sha256.New()
	digest.Write([]byte("QBTC/STORE/BLOCK-DATA/v1\x00"))
	var length [4]byte
	for _, raw := range transactions {
		binary.LittleEndian.PutUint32(length[:], uint32(len(raw)))
		digest.Write(length[:])
		digest.Write(raw)
	}
	return Hash(digest.Sum(nil))
}

// SnapshotCommitment validates the monetary invariant and hashes a complete
// execution snapshot with the wire version 1 state commitment.
func SnapshotCommitment(snapshot Snapshot) (Hash, error) {
	total := snapshot.BurnedFees
	if snapshot.GenesisSupply == 0 || snapshot.GenesisSupply > MaxMoney || snapshot.BurnedFees > snapshot.GenesisSupply {
		return Hash{}, ErrAmount
	}
	for _, output := range snapshot.UTXOs {
		next, err := addOutputAmount(total, output)
		if err != nil {
			return Hash{}, err
		}
		total = next
	}
	if total != snapshot.GenesisSupply {
		return Hash{}, ErrAmount
	}
	return stateHash(snapshot.State, snapshot.UTXOs), nil
}
