package nativelab

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"unicode/utf8"

	abci "github.com/cometbft/cometbft/abci/types"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	"github.com/gowebpki/jcs"
	utxo "github.com/qubitcdev-code/QBTC"
)

const AppVersion = 0x514e5231

// EngineGenesis derives every engine parameter from the trusted QNR1 profile.
func EngineGenesis(manifest []byte) (*types.GenesisDoc, error) {
	g, err := New(manifest)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(base64.RawURLEncoding.EncodeToString(manifest))
	if err != nil {
		return nil, err
	}
	params := types.DefaultConsensusParams()
	params.Validator.PubKeyTypes = []string{ml.KeyType}
	params.Version.App = AppVersion
	doc := &types.GenesisDoc{
		GenesisTime: g.at, ChainID: "qnr1-" + base64.RawURLEncoding.EncodeToString(g.network[:]),
		InitialHeight: 1, ConsensusParams: params, AppState: encoded,
	}
	for i, v := range g.validators {
		offset := 44 + i*validatorSize
		key, err := ml.NewPubKeyFromBytes(bytes.Clone(manifest[offset : offset+ml.PubKeySize]))
		if err != nil {
			return nil, err
		}
		doc.Validators = append(doc.Validators, types.GenesisValidator{Address: key.Address(), Power: v.Power, PubKey: key})
	}
	if err := doc.ValidateAndComplete(); err != nil {
		return nil, err
	}
	return doc, nil
}

// ParseEngineGenesis checks the document before the engine can fill defaults.
// The network identity still needs to be verified by the caller out of band.
func ParseEngineGenesis(raw []byte) (*types.GenesisDoc, []byte, error) {
	var top struct {
		State string `json:"app_state"`
	}
	if !utf8.Valid(raw) || json.Unmarshal(raw, &top) != nil {
		return nil, nil, utxo.ErrGenesis
	}
	canonical, err := jcs.Transform(raw)
	if err != nil {
		return nil, nil, utxo.ErrGenesis
	}
	manifest, err := base64.RawURLEncoding.Strict().DecodeString(top.State)
	if err != nil {
		return nil, nil, utxo.ErrGenesis
	}
	doc, err := EngineGenesis(manifest)
	if err != nil {
		return nil, nil, err
	}
	expected, err := cmtjson.Marshal(doc)
	if err != nil {
		return nil, nil, err
	}
	want, err := jcs.Transform(expected)
	if err != nil || !bytes.Equal(want, canonical) {
		return nil, nil, utxo.ErrGenesis
	}
	return doc, manifest, nil
}

func matchesInit(doc *types.GenesisDoc, r *abci.RequestInitChain) bool {
	if r == nil || r.ChainId != doc.ChainID || r.InitialHeight != doc.InitialHeight || !r.Time.Equal(doc.GenesisTime) || !bytes.Equal(r.AppStateBytes, doc.AppState) || len(r.Validators) != len(doc.Validators) {
		return false
	}
	params := doc.ConsensusParams.ToProto()
	if !proto.Equal(&params, r.ConsensusParams) {
		return false
	}
	for i, v := range doc.Validators {
		expected := types.TM2PB.NewValidatorUpdate(v.PubKey, v.Power)
		if !proto.Equal(&r.Validators[i], &expected) {
			return false
		}
	}
	return true
}
