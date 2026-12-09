// Package genesis validates the QBTC devnet manifest and binds it to CometBFT.
package genesis

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	utxo "github.com/qubitcdev-code/QBTC"

	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	"github.com/gowebpki/jcs"
)

const (
	validatorCount = 4
	maxAllocations = 65_535
	maxBlockBytes  = 2_097_152
	genesisLayout  = "2006-01-02T15:04:05Z"
	initialHeight  = 1
)

// Manifest holds the validated devnet network configuration.
type Manifest struct {
	canonical  []byte
	genesis    utxo.Genesis
	supply     utxo.Amount
	genesisAt  time.Time
	params     types.ConsensusParams
	validators [validatorCount]cometml.PubKey
}

type manifestJSON struct {
	Version     uint16            `json:"protocol_version"`
	Time        string            `json:"genesis_time"`
	Height      int64             `json:"initial_height"`
	Validators  []json.RawMessage `json:"validators"`
	Allocations []json.RawMessage `json:"allocations"`
	Params      json.RawMessage   `json:"consensus_params"`
}

type validatorJSON struct {
	PublicKey string `json:"public_key"`
	Power     uint8  `json:"power"`
}

type allocationJSON struct {
	Amount        string `json:"amount"`
	ConditionType uint8  `json:"condition_type"`
	OwnerID       string `json:"owner_id"`
}

// Parse validates a manifest and derives the network ID from its RFC 8785 bytes.
func Parse(raw []byte) (*Manifest, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, fmt.Errorf("genesis manifest must be valid UTF-8 JSON")
	}
	var input manifestJSON
	if err := decodeObject(raw, &input, "protocol_version", "genesis_time", "initial_height",
		"validators", "allocations", "consensus_params"); err != nil {
		return nil, fmt.Errorf("genesis manifest: %w", err)
	}
	if input.Version != utxo.WireVersion || input.Height != initialHeight {
		return nil, fmt.Errorf("genesis requires protocol version %d and initial height %d", utxo.WireVersion, initialHeight)
	}
	genesisAt, err := time.Parse(genesisLayout, input.Time)
	if err != nil || genesisAt.Format(genesisLayout) != input.Time || genesisAt.Year() < 1 || genesisAt.IsZero() {
		return nil, fmt.Errorf("genesis_time must be a UTC instant with whole seconds supported by CometBFT")
	}
	validators, err := parseValidators(input.Validators)
	if err != nil {
		return nil, err
	}
	allocations, supply, err := parseAllocations(input.Allocations)
	if err != nil {
		return nil, err
	}
	params, err := parseParams(input.Params)
	if err != nil {
		return nil, fmt.Errorf("consensus_params: %w", err)
	}

	canonical, err := jcs.Transform(raw)
	if err != nil {
		return nil, fmt.Errorf("canonicalize genesis manifest: %w", err)
	}
	hash := sha256.New()
	hash.Write([]byte("QBTC/NETWORK/v2\x00"))
	hash.Write(canonical)

	return &Manifest{
		canonical:  canonical,
		genesis:    utxo.Genesis{NetworkID: utxo.Hash(hash.Sum(nil)), Allocations: allocations},
		genesisAt:  genesisAt,
		supply:     supply,
		params:     params,
		validators: validators,
	}, nil
}

// CanonicalJSON returns a copy of the RFC 8785 manifest bytes.
func (m *Manifest) CanonicalJSON() []byte {
	return bytes.Clone(m.canonical)
}

// NetworkID returns the QBTC identifier committed by each transaction body.
func (m *Manifest) NetworkID() utxo.Hash {
	return m.genesis.NetworkID
}

// ChainID returns the corresponding CometBFT chain ID.
func (m *Manifest) ChainID() string {
	id := m.NetworkID()
	return "qbtc-" + base64.RawURLEncoding.EncodeToString(id[:])
}

// LedgerGenesis returns the inputs for durable UTXO initialization.
func (m *Manifest) LedgerGenesis() utxo.Genesis {
	return utxo.Genesis{NetworkID: m.NetworkID(), Allocations: slices.Clone(m.genesis.Allocations)}
}

// Supply returns the validated total supply in atomic units.
func (m *Manifest) Supply() utxo.Amount { return m.supply }

func decodeObject(raw []byte, target any, fields ...string) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return err
	}
	if len(object) != len(fields) {
		return fmt.Errorf("expected exactly these fields: %s", strings.Join(fields, ", "))
	}
	for _, field := range fields {
		value, exists := object[field]
		if !exists || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("missing or null field %q", field)
		}
	}
	return json.Unmarshal(raw, target)
}

func parseValidators(entries []json.RawMessage) ([validatorCount]cometml.PubKey, error) {
	var validators [validatorCount]cometml.PubKey
	if len(entries) != validatorCount {
		return validators, fmt.Errorf("expected exactly %d validators", validatorCount)
	}
	addresses := make(map[string]struct{}, validatorCount)
	var previous []byte
	for i, entry := range entries {
		var input validatorJSON
		if err := decodeObject(entry, &input, "public_key", "power"); err != nil {
			return validators, fmt.Errorf("validators[%d]: %w", i, err)
		}
		if input.Power != 1 {
			return validators, fmt.Errorf("validators[%d].power must be 1", i)
		}
		packed, err := decodeHex(input.PublicKey, cometml.PubKeySize)
		if err != nil {
			return validators, fmt.Errorf("validators[%d].public_key: %w", i, err)
		}
		if i > 0 && bytes.Compare(previous, packed) >= 0 {
			return validators, fmt.Errorf("validator public keys must be distinct and sorted by bytes")
		}
		key, err := cometml.NewPubKeyFromBytes(packed)
		if err != nil {
			return validators, fmt.Errorf("validators[%d].public_key: %w", i, err)
		}
		address := string(key.Address())
		if _, exists := addresses[address]; exists {
			return validators, fmt.Errorf("validators[%d] has a duplicate CometBFT address", i)
		}
		addresses[address] = struct{}{}
		validators[i] = key
		previous = packed
	}
	return validators, nil
}

func parseAllocations(entries []json.RawMessage) ([]utxo.Output, utxo.Amount, error) {
	if len(entries) == 0 || len(entries) > maxAllocations {
		return nil, utxo.Amount{}, fmt.Errorf("expected 1 through %d genesis allocations", maxAllocations)
	}
	outputs := make([]utxo.Output, 0, len(entries))
	var supply utxo.Amount
	for i, entry := range entries {
		var input allocationJSON
		if err := decodeObject(entry, &input, "amount", "condition_type", "owner_id"); err != nil {
			return nil, utxo.Amount{}, fmt.Errorf("allocations[%d]: %w", i, err)
		}
		amount, err := utxo.ParseAmount(input.Amount)
		if err != nil || amount.IsZero() {
			return nil, utxo.Amount{}, fmt.Errorf("allocations[%d].amount is malformed or exceeds the monetary bound", i)
		}
		if input.ConditionType != utxo.ConditionMLDSA65 {
			return nil, utxo.Amount{}, fmt.Errorf("allocations[%d].condition_type must be %d", i, utxo.ConditionMLDSA65)
		}
		owner, err := decodeHex(input.OwnerID, sha256.Size)
		if err != nil {
			return nil, utxo.Amount{}, fmt.Errorf("allocations[%d].owner_id: %w", i, err)
		}
		supply, err = supply.Add(amount)
		if err != nil {
			return nil, utxo.Amount{}, fmt.Errorf("allocations[%d] exceeds the total monetary bound", i)
		}
		outputs = append(outputs, utxo.Output{Amount: amount, ConditionType: input.ConditionType, OwnerID: utxo.Hash(owner)})
	}
	return outputs, supply, nil
}

func decodeHex(text string, size int) ([]byte, error) {
	if len(text) != 2*size {
		return nil, fmt.Errorf("expected %d lowercase hexadecimal characters", 2*size)
	}
	packed, err := hex.DecodeString(text)
	if err != nil || hex.EncodeToString(packed) != text {
		return nil, fmt.Errorf("expected lowercase hexadecimal")
	}
	return packed, nil
}

func parseParams(raw []byte) (types.ConsensusParams, error) {
	var params types.ConsensusParams
	// Compare canonical encodings to detect fields the engine would default,
	// ignore, or accept with a noncanonical 64-bit integer representation.
	if err := cmtjson.Unmarshal(raw, &params); err != nil {
		return params, err
	}
	actual, err := jcs.Transform(raw)
	if err != nil {
		return params, err
	}
	encoded, err := cmtjson.Marshal(&params)
	if err != nil {
		return params, err
	}
	expected, err := jcs.Transform(encoded)
	if err != nil {
		return params, err
	}
	if !bytes.Equal(actual, expected) {
		return params, fmt.Errorf("expected all CometBFT v0.40.1 fields in engine JSON encoding")
	}
	if err := params.ValidateBasic(); err != nil {
		return params, err
	}
	if params.Block.MaxBytes != maxBlockBytes || params.ABCI.VoteExtensionsEnableHeight != 0 ||
		params.Version.App != utxo.AppVersion || !slices.Equal(params.Validator.PubKeyTypes, []string{cometml.KeyType}) {
		return params, fmt.Errorf("unsupported QBTC devnet consensus parameters")
	}
	// The engine subtracts commit and header overhead before budgeting evidence.
	if params.Evidence.MaxBytes > types.MaxDataBytesNoEvidence(maxBlockBytes, validatorCount) {
		return params, fmt.Errorf("evidence budget leaves insufficient room for CometBFT overhead")
	}
	return params, nil
}
