// Package utxo implements the QBTC wire version 2 ledger state machine.
package utxo

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const (
	AppVersion          = 2
	WireVersion         = 2
	ConditionMLDSA65    = 1
	MaxInputs           = 16
	MaxOutputs          = 16
	MaxTransactionBytes = 131_072
	MaxBlockTxBytes     = 1_048_576
	MaxBlockInputs      = 128
	SpendContext        = "QBTC/TX/v2"
	txIDTag             = "QBTC/TXID/v2\x00"

	inputSize   = 36
	outputSize  = amountSize + 1 + sha256.Size
	witnessSize = mldsa65.PublicKeySize + mldsa65.SignatureSize
)

var (
	ErrEncoding      = errors.New("invalid transaction encoding")
	ErrNetwork       = errors.New("network identity mismatch")
	ErrAuthorization = errors.New("invalid input authorization")
	ErrInput         = errors.New("missing or duplicate input")
	ErrOutpoint      = errors.New("duplicate transaction or output")
	ErrAmount        = errors.New("invalid monetary amount")
	ErrBlockLimit    = errors.New("block transaction budget exceeded")
)

// Hash identifies networks, state commitments, and transaction bodies.
type Hash [sha256.Size]byte

// Outpoint identifies one output by its transaction ID and zero-based index.
type Outpoint struct {
	TxID  Hash
	Index uint32
}

// Output records an amount in atomic units and its spending condition.
type Output struct {
	Amount        Amount
	ConditionType uint8
	OwnerID       Hash
}

// Body contains the fields committed by the QBTC transaction ID.
type Body struct {
	NetworkID Hash
	Inputs    []Outpoint
	Outputs   []Output
}

// Witness contains the packed key and the external pure ML-DSA-65 signature.
type Witness struct {
	PublicKey [mldsa65.PublicKeySize]byte
	Signature [mldsa65.SignatureSize]byte
}

// Transaction is a decoded wire transaction with one witness per input.
type Transaction struct {
	Body
	Witnesses []Witness
}

// EncodeBody returns the canonical wire version 2 body.
func EncodeBody(body Body) ([]byte, error) {
	if len(body.Inputs) < 1 || len(body.Inputs) > MaxInputs ||
		len(body.Outputs) < 1 || len(body.Outputs) > MaxOutputs {
		return nil, fmt.Errorf("%w: input or output count", ErrEncoding)
	}
	raw := make([]byte, 0, 38+inputSize*len(body.Inputs)+outputSize*len(body.Outputs))
	raw = binary.LittleEndian.AppendUint16(raw, WireVersion)
	raw = append(raw, body.NetworkID[:]...)
	raw = binary.LittleEndian.AppendUint16(raw, uint16(len(body.Inputs)))
	for _, input := range body.Inputs {
		raw = appendOutpoint(raw, input)
	}
	raw = binary.LittleEndian.AppendUint16(raw, uint16(len(body.Outputs)))
	for _, output := range body.Outputs {
		if output.ConditionType != ConditionMLDSA65 {
			return nil, fmt.Errorf("%w: unknown condition", ErrEncoding)
		}
		raw = appendOutput(raw, output)
	}
	return raw, nil
}

// EncodeTransaction returns the complete canonical transaction.
func EncodeTransaction(tx Transaction) ([]byte, error) {
	raw, err := EncodeBody(tx.Body)
	if err != nil {
		return nil, err
	}
	if len(tx.Witnesses) != len(tx.Inputs) {
		return nil, fmt.Errorf("%w: witness count", ErrEncoding)
	}
	for _, witness := range tx.Witnesses {
		raw = append(raw, witness.PublicKey[:]...)
		raw = append(raw, witness.Signature[:]...)
	}
	return raw, nil
}

// DecodeTransaction enforces the wire structure and exact lengths before copying witnesses.
func DecodeTransaction(raw []byte) (Transaction, error) {
	tx, _, err := decodeTransaction(raw)
	return tx, err
}

// TransactionBuffer provides caller-owned storage for a single input,
// witness and output. Its zero value is ready to use.
type TransactionBuffer struct {
	input   [1]Outpoint
	output  [1]Output
	witness [1]Witness
}

// Decode checks the same wire rules as DecodeTransaction. The result may
// borrow storage until the next call on b. Do not share b between callers.
// Larger transactions allocate the additional slices they need.
func (b *TransactionBuffer) Decode(raw []byte) (Transaction, error) {
	tx, _, err := b.decode(raw)
	return tx, err
}

func decodeTransaction(raw []byte) (Transaction, []byte, error) {
	return (*TransactionBuffer)(nil).decode(raw)
}

func (b *TransactionBuffer) decode(raw []byte) (Transaction, []byte, error) {
	if len(raw) < 38 || len(raw) > MaxTransactionBytes {
		return Transaction{}, nil, fmt.Errorf("%w: transaction size", ErrEncoding)
	}
	if binary.LittleEndian.Uint16(raw) != WireVersion {
		return Transaction{}, nil, fmt.Errorf("%w: unsupported version", ErrEncoding)
	}
	numInputs := int(binary.LittleEndian.Uint16(raw[34:]))
	outputCountOffset := 36 + inputSize*numInputs
	if numInputs < 1 || numInputs > MaxInputs || len(raw) < outputCountOffset+2 {
		return Transaction{}, nil, fmt.Errorf("%w: input count or truncated inputs", ErrEncoding)
	}
	numOutputs := int(binary.LittleEndian.Uint16(raw[outputCountOffset:]))
	outputOffset := outputCountOffset + 2
	bodySize := outputOffset + outputSize*numOutputs
	if numOutputs < 1 || numOutputs > MaxOutputs || len(raw) != bodySize+witnessSize*numInputs {
		return Transaction{}, nil, fmt.Errorf("%w: output count or transaction length", ErrEncoding)
	}

	var tx Transaction
	copy(tx.NetworkID[:], raw[2:34])
	if b != nil && numInputs == 1 {
		tx.Inputs = b.input[:]
	} else {
		tx.Inputs = make([]Outpoint, numInputs)
	}
	for i := range tx.Inputs {
		tx.Inputs[i] = readOutpoint(raw[36+i*inputSize:])
	}
	if b != nil && numOutputs == 1 {
		tx.Outputs = b.output[:]
	} else {
		tx.Outputs = make([]Output, numOutputs)
	}
	for i := range tx.Outputs {
		output := readOutput(raw[outputOffset+i*outputSize:])
		if output.ConditionType != ConditionMLDSA65 {
			return Transaction{}, nil, fmt.Errorf("%w: unknown condition", ErrEncoding)
		}
		tx.Outputs[i] = output
	}
	if b != nil && numInputs == 1 {
		tx.Witnesses = b.witness[:]
	} else {
		tx.Witnesses = make([]Witness, numInputs)
	}
	for i := range tx.Witnesses {
		offset := bodySize + i*witnessSize
		copy(tx.Witnesses[i].PublicKey[:], raw[offset:offset+mldsa65.PublicKeySize])
		copy(tx.Witnesses[i].Signature[:], raw[offset+mldsa65.PublicKeySize:offset+witnessSize])
	}
	return tx, raw[:bodySize], nil
}

// TransactionIDs returns the body ID and the exact broadcast-byte hash.
func TransactionIDs(raw []byte) (txID, transportID Hash, err error) {
	_, body, err := decodeTransaction(raw)
	if err != nil {
		return Hash{}, Hash{}, err
	}
	return taggedHash(txIDTag, body), sha256.Sum256(raw), nil
}

// OwnerID returns the condition type 1 owner ID for a packed ML-DSA-65 public key.
func OwnerID(publicKey [mldsa65.PublicKeySize]byte) Hash {
	return taggedHash("QBTC/OWNER/v1\x00", publicKey[:])
}

// SpendMessage encodes the bytes to sign with the external pure ML-DSA-65
// interface and SpendContext.
func SpendMessage(body Body, inputIndex uint32, previous Output) ([]byte, error) {
	if uint64(inputIndex) >= uint64(len(body.Inputs)) {
		return nil, ErrInput
	}
	raw, err := EncodeBody(body)
	if err != nil {
		return nil, err
	}
	return spendMessage(raw, inputIndex, previous), nil
}

func spendMessage(body []byte, inputIndex uint32, previous Output) []byte {
	const tag = "QBTC/SPEND/v2\x00"
	message := make([]byte, 0, len(tag)+len(body)+4+outputSize)
	message = append(message, tag...)
	message = append(message, body...)
	message = binary.LittleEndian.AppendUint32(message, inputIndex)
	return appendOutput(message, previous)
}

func taggedHash(tag string, value []byte) Hash {
	digest := sha256.New()
	digest.Write([]byte(tag))
	digest.Write(value)
	return Hash(digest.Sum(nil))
}

func appendOutpoint(raw []byte, outpoint Outpoint) []byte {
	raw = append(raw, outpoint.TxID[:]...)
	return binary.LittleEndian.AppendUint32(raw, outpoint.Index)
}

func readOutpoint(raw []byte) Outpoint {
	return Outpoint{TxID: Hash(raw[:32]), Index: binary.LittleEndian.Uint32(raw[32:])}
}

func appendOutput(raw []byte, output Output) []byte {
	raw = output.Amount.appendLE(raw)
	raw = append(raw, output.ConditionType)
	return append(raw, output.OwnerID[:]...)
}

func readOutput(raw []byte) Output {
	return Output{
		Amount:        readAmountLE(raw),
		ConditionType: raw[amountSize],
		OwnerID:       Hash(raw[amountSize+1 : outputSize]),
	}
}
