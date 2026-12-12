package assetlab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	"github.com/qubitcdev-code/QBTC/genesis"
)

func labBase(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../genesis/testdata/devnet-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func labManifest(t *testing.T) *Manifest {
	t.Helper()
	raw := fmt.Appendf(nil, `{"experiment":"QAL1","base":%s}`, labBase(t))
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func labEngineJSON(t *testing.T, doc *types.GenesisDoc) []byte {
	t.Helper()
	raw, err := cmtjson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestLabGenesisFixture(t *testing.T) {
	base, err := genesis.Parse(labBase(t))
	if err != nil {
		t.Fatal(err)
	}
	m := labManifest(t)
	const network = "9ff7634a95ebba154d42042d6ba2ad2c3447a93270397d17a85f8d13b3c5fc2c"
	const chain = "qal1-n_djSpXruhVNQgQta6KtLDRHqTJwOX0XqF-NE7PF_Cw"
	canonical := fmt.Appendf(nil, `{"base":%s,"experiment":"QAL1"}`, base.CanonicalJSON())
	if fmt.Sprintf("%x", m.NetworkID()) != network || m.ChainID() != chain || !bytes.Equal(m.CanonicalJSON(), canonical) {
		t.Fatal("unexpected QAL1 network or canonical document")
	}
	if !slices.Equal(m.Allocations(), base.LedgerGenesis().Allocations) {
		t.Fatal("changed base allocations")
	}
	want := base.CometGenesis()
	want.AppState = canonical
	want.ChainID = chain
	want.ConsensusParams.Version.App = 14401
	if !reflect.DeepEqual(m.CometGenesis(), want) {
		t.Fatal("wrong derived genesis")
	}
	if _, err := genesis.Parse(m.CanonicalJSON()); err == nil {
		t.Fatal("v2 parser accepted QAL1 manifest")
	}
	raw := labEngineJSON(t, m.CometGenesis())
	if _, _, err := genesis.ParseCometGenesis(raw); err == nil {
		t.Fatal("v2 parser accepted QAL1 engine genesis")
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseEngineGenesis(pretty.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if parsed.NetworkID() != m.NetworkID() || !bytes.Equal(parsed.CanonicalJSON(), canonical) {
		t.Fatal("engine round trip altered network")
	}

	m.CanonicalJSON()[0] = 'x'
	m.Allocations()[0].OwnerID[0] ^= 1
	doc := m.CometGenesis()
	doc.AppState[0] = 'x'
	doc.Validators[0].Address[0] ^= 1
	doc.ConsensusParams.Validator.PubKeyTypes[0] = "other"
	if !bytes.Equal(labEngineJSON(t, m.CometGenesis()), raw) || !slices.Equal(m.Allocations(), base.LedgerGenesis().Allocations) {
		t.Fatal("returned values alias manifest state")
	}
}

func TestLabManifestRejectsInvalidWrappers(t *testing.T) {
	base := string(labBase(t))
	valid := string(labManifest(t).CanonicalJSON())
	for name, raw := range map[string]string{
		"ordinary v2":       base,
		"unknown field":     `{"ignored":0,` + valid[1:],
		"duplicate field":   `{"experiment":"QAL1",` + valid[1:],
		"escaped duplicate": `{"e\u0078periment":"QAL1",` + valid[1:],
		"case alias":        `{"Experiment":"QAL1","base":` + base + "}",
		"wrong tag":         `{"experiment":"QAL2","base":` + base + "}",
		"missing base":      `{"experiment":"QAL1"}`,
		"null base":         `{"experiment":"QAL1","base":null}`,
		"invalid UTF-8":     valid + "\xff",
		"trailing JSON":     valid + "{}",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseManifest([]byte(raw)); err == nil {
				t.Fatal("invalid wrapper accepted")
			}
		})
	}
	for _, replacement := range []string{`"protocol_version":2,"protocol_version":2`, `"protocol_version":1`, `"protocol_version":2.0`} {
		raw := bytes.Replace([]byte(valid), []byte(`"protocol_version":2`), []byte(replacement), 1)
		if _, err := ParseManifest(raw); err == nil {
			t.Fatalf("accepted base containing %s", replacement)
		}
	}
}

func TestLabEngineGenesisMismatches(t *testing.T) {
	m := labManifest(t)
	for name, mutate := range map[string]func(*types.GenesisDoc){
		"chain":                func(d *types.GenesisDoc) { d.ChainID += "x" },
		"time":                 func(d *types.GenesisDoc) { d.GenesisTime = d.GenesisTime.Add(time.Second) },
		"default height":       func(d *types.GenesisDoc) { d.InitialHeight = 0 },
		"app hash":             func(d *types.GenesisDoc) { d.AppHash = []byte{1} },
		"voting power":         func(d *types.GenesisDoc) { d.Validators[0].Power++ },
		"order":                func(d *types.GenesisDoc) { slices.Reverse(d.Validators) },
		"missing address":      func(d *types.GenesisDoc) { d.Validators[0].Address = nil },
		"missing params":       func(d *types.GenesisDoc) { d.ConsensusParams = nil },
		"ordinary app version": func(d *types.GenesisDoc) { d.ConsensusParams.Version.App = 2 },
		"engine budget":        func(d *types.GenesisDoc) { d.ConsensusParams.Block.MaxBytes++ },
		"ordinary app state":   func(d *types.GenesisDoc) { d.AppState = labBase(t) },
		"changed allocation": func(d *types.GenesisDoc) {
			d.AppState = bytes.Replace(d.AppState, []byte("100000000000000000000"), []byte("100000000000000000001"), 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			doc := m.CometGenesis()
			mutate(doc)
			if _, err := ParseEngineGenesis(labEngineJSON(t, doc)); err == nil {
				t.Fatal("accepted inconsistent engine genesis")
			}
		})
	}
	raw := labEngineJSON(t, m.CometGenesis())
	for _, prefix := range []string{`{"extra":true,`, `{"chain_id":"duplicate",`} {
		if _, err := ParseEngineGenesis(append([]byte(prefix), raw[1:]...)); err == nil {
			t.Fatal("accepted extra engine field")
		}
	}
}
