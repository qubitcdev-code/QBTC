package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cometbft/cometbft/types"
)

func TestEngineProfile(t *testing.T) {
	f := genesis()
	params := types.DefaultConsensusParams()
	params.Validator.PubKeyTypes = []string{ml.KeyType}
	params.Version.App = 0x514e5231
	if err := params.ValidateBasic(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(base64.RawURLEncoding.EncodeToString(f.manifest))
	if err != nil {
		t.Fatal(err)
	}
	g := types.GenesisDoc{ConsensusParams: params, ChainID: example().Chain, GenesisTime: time.Unix(epoch, 0).UTC(), InitialHeight: 1, AppState: data}
	for i, v := range f.validators.Validators {
		if i > 0 && bytes.Compare(g.Validators[i-1].Address, v.Address) >= 0 {
			t.Fatal("noncanonical slot")
		}
		g.Validators = append(g.Validators, types.GenesisValidator{Address: v.Address, PubKey: v.PubKey, Power: v.VotingPower})
	}
	if err := g.ValidateAndComplete(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(g.ValidatorHash(), f.validators.Hash()) || !g.GenesisTime.Equal(time.Date(2000, time.February, 29, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("engine profile mismatch")
	}
	// This value must be rejected before engine defaults supply local time.
	if !time.Unix(-62135596800, 0).UTC().IsZero() {
		t.Fatal("unexpected zero-time sentinel")
	}
}
