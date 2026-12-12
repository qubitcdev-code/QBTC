package assetlab

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	"github.com/gowebpki/jcs"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

// Manifest binds the experiment to its complete, canonical genesis wrapper.
type Manifest struct {
	canonical []byte
	network   utxo.Hash
	base      *genesis.Manifest
}

// Reject duplicate keys at every level before interpreting any fields.
// Keep the original value tokens so genesis.Parse can enforce integer types.
func genesisObject(raw []byte) (map[string]json.RawMessage, []byte, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, nil, errors.New("QAL1 genesis requires valid UTF-8 JSON")
	}
	canonical, err := jcs.Transform(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("canonicalize QAL1 genesis: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, nil, err
	}
	return fields, canonical, nil
}

// ParseManifest accepts only the QAL1 wrapper around a validated v2 manifest.
func ParseManifest(raw []byte) (*Manifest, error) {
	fields, canonical, err := genesisObject(raw)
	if err != nil {
		return nil, err
	}
	var experiment string
	if len(fields) != 2 || fields["base"] == nil || json.Unmarshal(fields["experiment"], &experiment) != nil || experiment != wireMagic {
		return nil, errors.New("expected exactly experiment \"QAL1\" and base in the manifest")
	}
	base, err := genesis.Parse(fields["base"])
	if err != nil {
		return nil, fmt.Errorf("invalid QAL1 base manifest: %w", err)
	}
	return &Manifest{canonical: canonical, network: hash("network", canonical), base: base}, nil
}

func (m *Manifest) NetworkID() utxo.Hash { return m.network }
func (m *Manifest) ChainID() string {
	return "qal1-" + base64.RawURLEncoding.EncodeToString(m.network[:])
}
func (m *Manifest) CanonicalJSON() []byte      { return bytes.Clone(m.canonical) }
func (m *Manifest) Allocations() []utxo.Output { return m.base.LedgerGenesis().Allocations }

// CometGenesis generates a fresh engine document without modifying the base.
func (m *Manifest) CometGenesis() *types.GenesisDoc {
	doc := m.base.CometGenesis()
	doc.ChainID = m.ChainID()
	doc.AppState = m.CanonicalJSON()
	doc.ConsensusParams.Version.App = Schema
	return doc
}

// ParseEngineGenesis checks every field against the derived engine document
// before CometBFT can supply defaults or ignore unrecognized fields.
func ParseEngineGenesis(raw []byte) (*Manifest, error) {
	fields, canonical, err := genesisObject(raw)
	if err != nil {
		return nil, err
	}
	m, err := ParseManifest(fields["app_state"])
	if err != nil {
		return nil, fmt.Errorf("invalid QAL1 app_state: %w", err)
	}
	doc := m.CometGenesis()
	expected, err := cmtjson.Marshal(doc)
	if err != nil {
		return nil, err
	}
	want, err := jcs.Transform(expected)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(canonical, want) {
		return nil, errors.New("engine genesis differs from the derived QAL1 document")
	}
	if err := doc.ValidateAndComplete(); err != nil {
		return nil, err
	}
	return m, nil
}
