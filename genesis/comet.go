package genesis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"unicode/utf8"

	cometml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	"github.com/gowebpki/jcs"
)

// CometGenesis builds a new CometBFT genesis document for this manifest.
// The application provides the initial AppHash through InitChain.
func (m *Manifest) CometGenesis() *types.GenesisDoc {
	params := m.params
	params.Validator.PubKeyTypes = slices.Clone(params.Validator.PubKeyTypes)
	validators := make([]types.GenesisValidator, len(m.validators))
	for i, key := range m.validators {
		validators[i] = types.GenesisValidator{Address: key.Address(), PubKey: key, Power: 1}
	}
	return &types.GenesisDoc{
		GenesisTime:     m.genesisAt,
		ChainID:         m.ChainID(),
		InitialHeight:   initialHeight,
		ConsensusParams: &params,
		Validators:      validators,
		AppState:        m.CanonicalJSON(),
	}
}

// ParseCometGenesis validates a CometBFT genesis file against its embedded
// QBTC manifest before the engine can fill missing values with defaults.
func ParseCometGenesis(raw []byte) (*Manifest, *types.GenesisDoc, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, nil, fmt.Errorf("CometBFT genesis must be valid UTF-8 JSON")
	}
	if _, err := jcs.Transform(raw); err != nil {
		return nil, nil, fmt.Errorf("invalid CometBFT genesis JSON: %w", err)
	}
	var fields struct {
		Params   json.RawMessage `json:"consensus_params"`
		AppState json.RawMessage `json:"app_state"`
	}
	expectedFields := []string{"app_state", "chain_id", "consensus_params", "genesis_time", "initial_height", "validators"}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, nil, err
	}
	if _, hasAppHash := object["app_hash"]; hasAppHash {
		expectedFields = append(expectedFields, "app_hash")
	}
	if err := decodeObject(raw, &fields, expectedFields...); err != nil {
		return nil, nil, fmt.Errorf("CometBFT genesis: %w", err)
	}
	m, err := Parse(fields.AppState)
	if err != nil {
		return nil, nil, fmt.Errorf("CometBFT app_state: %w", err)
	}
	params, err := parseParams(fields.Params)
	if err != nil {
		return nil, nil, fmt.Errorf("CometBFT consensus_params: %w", err)
	}
	if !reflect.DeepEqual(params, m.params) {
		return nil, nil, fmt.Errorf("CometBFT consensus_params differ from the QBTC manifest")
	}

	var doc types.GenesisDoc
	if err := cmtjson.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	if doc.ChainID != m.ChainID() || !doc.GenesisTime.Equal(m.genesisAt) || doc.InitialHeight != initialHeight {
		return nil, nil, fmt.Errorf("CometBFT chain ID, time, or initial height differs from the QBTC manifest")
	}
	if len(doc.AppHash) != 0 {
		return nil, nil, fmt.Errorf("QBTC genesis app_hash must be empty before InitChain")
	}
	if err := m.validateEngineValidators(doc.Validators); err != nil {
		return nil, nil, err
	}
	if err := doc.ValidateAndComplete(); err != nil {
		return nil, nil, err
	}
	return m, &doc, nil
}

func (m *Manifest) validateEngineValidators(validators []types.GenesisValidator) error {
	if len(validators) != len(m.validators) {
		return fmt.Errorf("CometBFT genesis requires %d validators", len(m.validators))
	}
	expected := make(map[string][]byte, len(m.validators))
	for _, key := range m.validators {
		expected[string(key.Address())] = key.Bytes()
	}
	for i, validator := range validators {
		if validator.PubKey == nil || validator.PubKey.Type() != cometml.KeyType || validator.Power != 1 {
			return fmt.Errorf("CometBFT validators[%d] must use ML-DSA-65 and voting power 1", i)
		}
		address := string(validator.Address)
		packed, exists := expected[address]
		if !exists || !bytes.Equal(packed, validator.PubKey.Bytes()) {
			return fmt.Errorf("CometBFT validators[%d] has an unknown or repeated validator identity", i)
		}
		delete(expected, address)
	}
	return nil
}
