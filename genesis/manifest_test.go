package genesis

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	circl "github.com/cloudflare/circl/sign/mldsa/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
)

func fixture(t *testing.T, file string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func parseFixture(t *testing.T) *Manifest {
	t.Helper()
	m, err := Parse(fixture(t, "devnet-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDevnetGenesisVector(t *testing.T) {
	m := parseFixture(t)
	if !m.genesisAt.Before(time.Now()) {
		t.Fatal("devnet fixture must start without waiting for its genesis time")
	}
	if !bytes.Equal(m.CanonicalJSON(), fixture(t, "devnet-v2.jcs.json")) {
		t.Fatal("canonical manifest differs from the independently encoded fixture")
	}
	var vector struct {
		NetworkID          string   `json:"network_id"`
		ChainID            string   `json:"chain_id"`
		GenesisTxID        string   `json:"genesis_tx_id"`
		ValidatorAddresses []string `json:"validator_addresses"`
		InitialRecords     []string `json:"initial_records"`
		InitialAppHash     string   `json:"initial_app_hash"`
	}
	if err := json.Unmarshal(fixture(t, "devnet-v2-vector.json"), &vector); err != nil {
		t.Fatal(err)
	}
	requireHex := func(label string, raw []byte, expected string) {
		t.Helper()
		if got := hex.EncodeToString(raw); got != expected {
			t.Fatalf("%s: got %s, want %s", label, got, expected)
		}
	}

	id := m.NetworkID()
	requireHex("network ID", id[:], vector.NetworkID)
	txID := utxo.GenesisTxID(id)
	requireHex("genesis transaction ID", txID[:], vector.GenesisTxID)
	if m.ChainID() != vector.ChainID || len(m.ChainID()) != 48 {
		t.Fatalf("unexpected chain ID %q", m.ChainID())
	}
	var expectedKeys [][]byte
	for firstByte := byte(0xa1); firstByte <= 0xa4; firstByte++ {
		// These consensus test seeds are distinct from transaction test seeds.
		publicKey, _ := circl.NewKeyFromSeed(&[circl.SeedSize]byte{firstByte})
		expectedKeys = append(expectedKeys, publicKey.Bytes())
	}
	slices.SortFunc(expectedKeys, bytes.Compare)
	doc := m.CometGenesis()
	if len(doc.Validators) != len(expectedKeys) || len(doc.Validators) != len(vector.ValidatorAddresses) {
		t.Fatal("validator count differs from the fixture")
	}
	for i, validator := range doc.Validators {
		if !bytes.Equal(validator.PubKey.Bytes(), expectedKeys[i]) || validator.Power != 1 {
			t.Fatalf("unexpected validator at index %d", i)
		}
		requireHex("validator address", validator.Address, vector.ValidatorAddresses[i])
	}

	configuration := m.LedgerGenesis()
	db, err := utxo.Open(filepath.Join(t.TempDir(), "genesis.db"), configuration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash, err := db.InitChain(configuration)
	if err != nil {
		t.Fatal(err)
	}
	requireHex("app hash", hash[:], vector.InitialAppHash)
	state, err := db.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	amount, err := utxo.ParseQBTC("100")
	if err != nil {
		t.Fatal(err)
	}
	if state.Height != 0 || !state.Initialized || state.NetworkID != id || state.AppHash != hash ||
		!state.BurnedFees.IsZero() || state.GenesisSupply != amount ||
		len(state.UTXOs) != 1 || len(vector.InitialRecords) != 1 {
		t.Fatalf("unexpected initial state: %+v", state.State)
	}
	key, _ := circl.NewKeyFromSeed(&[circl.SeedSize]byte{1})
	want := utxo.Output{
		Amount: amount, ConditionType: utxo.ConditionMLDSA65, OwnerID: utxo.OwnerID([circl.PublicKeySize]byte(key.Bytes())),
	}
	outpoint := utxo.Outpoint{TxID: txID}
	got, exists := state.UTXOs[outpoint]
	if !exists || got != want {
		t.Fatalf("unexpected genesis allocation: %+v, found %t", got, exists)
	}
	record := binary.LittleEndian.AppendUint32(slices.Clone(outpoint.TxID[:]), outpoint.Index)
	encodedAmount, _ := new(big.Int).SetString(got.Amount.String(), 10)
	var amountBytes [16]byte
	encodedAmount.FillBytes(amountBytes[:])
	slices.Reverse(amountBytes[:])
	record = append(record, amountBytes[:]...)
	record = append(record, got.ConditionType)
	record = append(record, got.OwnerID[:]...)
	requireHex("initial UTXO record", record, vector.InitialRecords[0])
}

func TestManifestNetworkIdentity(t *testing.T) {
	raw := fixture(t, "devnet-v2.json")
	original := parseFixture(t)
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	reformatted, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	equivalent, err := Parse(reformatted)
	if err != nil {
		t.Fatal(err)
	}
	if equivalent.NetworkID() != original.NetworkID() ||
		equivalent.ChainID() != original.ChainID() || !bytes.Equal(equivalent.CanonicalJSON(), original.CanonicalJSON()) {
		t.Fatal("whitespace or object order changed the network identity")
	}

	for _, tc := range []struct{ name, old, replacement string }{
		{"time", "2025-01-01T00:00:00Z", "2025-01-01T00:00:01Z"},
		{"allocation", "\"100000000000000000000\"", "\"100000000000000000001\""},
		{"consensus", "\"100000\"", "\"100001\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkChangedIdentity(t, original, replaceFixture(t, raw, tc.old, tc.replacement))
		})
	}
	t.Run("validator", func(t *testing.T) {
		rawKey := original.validators[len(original.validators)-1].Bytes()
		replacement := slices.Clone(rawKey)
		replacement[len(replacement)-1] ^= 1
		checkChangedIdentity(t, original, replaceFixture(t, raw, hex.EncodeToString(rawKey), hex.EncodeToString(replacement)))
	})

	t.Run("allocation order", func(t *testing.T) {
		allocation := original.LedgerGenesis().Allocations[0]
		owner := hex.EncodeToString(allocation.OwnerID[:])
		marshal := func(entries []allocationJSON) []byte {
			t.Helper()
			data, err := json.Marshal(entries)
			if err != nil {
				t.Fatal(err)
			}
			return replaceFixture(t, raw, string(decoded["allocations"]), string(data))
		}
		first := allocationJSON{Amount: "7", ConditionType: 1, OwnerID: owner}
		second := allocationJSON{Amount: "3", ConditionType: 1, OwnerID: owner}
		ordered, err := Parse(marshal([]allocationJSON{first, second}))
		if err != nil {
			t.Fatal(err)
		}
		reversed := checkChangedIdentity(t, ordered, marshal([]allocationJSON{second, first}))
		for _, candidate := range []*Manifest{ordered, reversed} {
			g := candidate.LedgerGenesis()
			firstAmount := uint64(7)
			if candidate == reversed {
				firstAmount = 3
			}
			if len(g.Allocations) != 2 || g.Allocations[0].Amount != utxo.AmountFromUint64(firstAmount) || g.Allocations[1].Amount != utxo.AmountFromUint64(10-firstAmount) {
				t.Fatalf("allocation order changed: %+v", g.Allocations)
			}
		}
	})
}

func checkChangedIdentity(t *testing.T, original *Manifest, raw []byte) *Manifest {
	t.Helper()
	changed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if changed.NetworkID() == original.NetworkID() || changed.ChainID() == original.ChainID() {
		t.Fatal("a semantic change retained the old identity")
	}
	return changed
}

func replaceFixture(t *testing.T, input []byte, old, replacement string) []byte {
	t.Helper()
	if !bytes.Contains(input, []byte(old)) {
		t.Fatalf("fixture does not contain %q", old)
	}
	return bytes.Replace(input, []byte(old), []byte(replacement), 1)
}

func TestRejectInvalidManifest(t *testing.T) {
	raw := fixture(t, "devnet-v2.json")
	m := parseFixture(t)
	keyA := hex.EncodeToString(m.validators[0].Bytes())
	keyB := hex.EncodeToString(m.validators[1].Bytes())
	for _, tc := range []struct{ name, old, replacement string }{
		{"fractional version", "\"protocol_version\": 2", "\"protocol_version\": 2.0"},
		{"duplicate root property", "\"initial_height\": 1", "\"initial_height\": 1, \"initial_height\": 1"},
		{"network ID in manifest", "\"initial_height\": 1", "\"initial_height\": 1, \"network_id\": \"unused\""},
		{"wrong field case", "\"initial_height\"", "\"Initial_height\""},
		{"null height", "\"initial_height\": 1", "\"initial_height\": null"},
		{"lost height", "  \"initial_height\": 1,\n", ""},
		{"empty time", "2025-01-01T00:00:00Z", ""},
		{"outside protobuf timestamp range", "2025-01-01T00:00:00Z", "0000-01-01T00:00:00Z"},
		{"engine zero-time sentinel", "2025-01-01T00:00:00Z", "0001-01-01T00:00:00Z"},
		{"fractional time", "2025-01-01T00:00:00Z", "2025-01-01T00:00:00.1Z"},
		{"non-UTC text", "2025-01-01T00:00:00Z", "2025-01-01T00:00:00+00:00"},
		{"invalid date", "2025-01-01T00:00:00Z", "2026-02-30T00:00:00Z"},
		{"uppercase key", keyA, strings.ToUpper(keyA)},
		{"duplicate validator", keyB, keyA},
		{"unsorted validator key", keyA, strings.Repeat("ff", len(keyA)/2)},
		{"wrong power", "\"power\": 1", "\"power\": 2"},
		{"unknown validator field", "\"power\": 1", "\"power\": 1, \"address\": \"\""},
		{"zero amount", "\"100000000000000000000\"", "\"0\""},
		{"amount overflow", "\"100000000000000000000\"", "\"92233720368547758070000000001\""},
		{"amount with leading zero", "\"100000000000000000000\"", "\"0100000000000000000000\""},
		{"amount as JSON number", "\"100000000000000000000\"", "100000000000000000000"},
		{"escaped equivalent property", "\"condition_type\": 1", "\"condition_type\": 1, \"condition_typ\\u0065\": 1"},
		{"unknown condition", "\"condition_type\": 1", "\"condition_type\": 2"},
		{"wrong block limit", "\"2097152\"", "\"2097151\""},
		{"unsafe evidence limit", "\"262144\"", "\"2097152\""},
		{"unknown engine field", "\"max_gas\": \"-1\"", "\"max_gas\": \"-1\", \"future\": true"},
		{"numeric app version", "\"app\": \"2\"", "\"app\": 2"},
		{"null engine authority", "\"authority\": \"\"", "\"authority\": null"},
		{"vote extensions enabled", "\"vote_extensions_enable_height\": \"0\"", "\"vote_extensions_enable_height\": \"1\""},
		{"wrong key algorithm", "\"ml_dsa_65\"", "\"ed25519\""},
		{"invalid Unicode in authority", "\"authority\": \"\"", "\"authority\": \"\\uD800\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(replaceFixture(t, raw, tc.old, tc.replacement)); err == nil {
				t.Fatal("invalid genesis manifest was accepted")
			}
		})
	}

	t.Run("allocation sum overflow", func(t *testing.T) {
		var fields manifestJSON
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		var allocation allocationJSON
		if err := json.Unmarshal(fields.Allocations[0], &allocation); err != nil {
			t.Fatal(err)
		}
		allocation.Amount = utxo.MaxAmount().String()
		first, err := json.Marshal(allocation)
		if err != nil {
			t.Fatal(err)
		}
		added := replaceFixture(t, raw, string(fields.Allocations[0]), string(first)+","+string(fields.Allocations[0]))
		if _, err := Parse(added); err == nil {
			t.Fatal("genesis supply overflow accepted")
		}
	})
}

func TestParseCometGenesis(t *testing.T) {
	m := parseFixture(t)
	doc := m.CometGenesis()
	slices.Reverse(doc.Validators)
	raw := marshalEngine(t, doc)
	validated, parsed, err := ParseCometGenesis(raw)
	if err != nil {
		t.Fatal(err)
	}
	if validated.NetworkID() != m.NetworkID() || parsed.ChainID != m.ChainID() ||
		!bytes.Equal(parsed.Validators[0].Address, doc.Validators[0].Address) {
		t.Fatal("engine validation did not preserve the network and engine validator order")
	}
	for _, tc := range []struct {
		name   string
		change func(*types.GenesisDoc)
	}{
		{"other chain", func(d *types.GenesisDoc) { d.ChainID += "x" }},
		{"height that engine defaults", func(d *types.GenesisDoc) { d.InitialHeight = 0 }},
		{"other time", func(d *types.GenesisDoc) { d.GenesisTime = d.GenesisTime.Add(time.Second) }},
		{"other app hash", func(d *types.GenesisDoc) { d.AppHash = []byte{1} }},
		{"other voting power", func(d *types.GenesisDoc) { d.Validators[0].Power = 2 }},
		{"repeated validator", func(d *types.GenesisDoc) { d.Validators[0] = d.Validators[1] }},
		{"wrong address", func(d *types.GenesisDoc) { d.Validators[0].Address = d.Validators[1].Address }},
		{"missing address", func(d *types.GenesisDoc) { d.Validators[0].Address = nil }},
		{"other evidence profile", func(d *types.GenesisDoc) { d.ConsensusParams.Evidence.MaxAgeNumBlocks++ }},
		{"default consensus profile", func(d *types.GenesisDoc) { d.ConsensusParams = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := m.CometGenesis()
			tc.change(bad)
			if _, _, err := ParseCometGenesis(marshalEngine(t, bad)); err == nil {
				t.Fatal("mismatched engine genesis was accepted")
			}
		})
	}

	t.Run("unknown engine consensus field", func(t *testing.T) {
		bad := replaceFixture(t, raw, "\"max_gas\":\"-1\"", "\"max_gas\":\"-1\",\"future\":true")
		if _, _, err := ParseCometGenesis(bad); err == nil {
			t.Fatal("unknown engine consensus field was accepted")
		}
	})
	t.Run("changed embedded manifest", func(t *testing.T) {
		bad := replaceFixture(t, raw, "\"100000000000000000000\"", "\"100000000000000000001\"")
		if _, _, err := ParseCometGenesis(bad); err == nil {
			t.Fatal("engine genesis with a changed manifest was accepted")
		}
	})
}

func TestManifestCopies(t *testing.T) {
	m := parseFixture(t)
	before := marshalEngine(t, m.CometGenesis())
	m.CanonicalJSON()[0] = 'x'
	m.LedgerGenesis().Allocations[0].Amount = utxo.AmountFromUint64(1)
	doc := m.CometGenesis()
	doc.AppState[0] = 'x'
	doc.ConsensusParams.Validator.PubKeyTypes[0] = "ed25519"
	doc.Validators[0].Address[0] ^= 1
	if !bytes.Equal(before, marshalEngine(t, m.CometGenesis())) || m.LedgerGenesis().Allocations[0].Amount.String() != "100000000000000000000" {
		t.Fatal("exported values mutated the validated genesis configuration")
	}
}

func marshalEngine(t *testing.T, doc *types.GenesisDoc) []byte {
	t.Helper()
	raw, err := cmtjson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestRejectWireV1Manifest(t *testing.T) {
	if _, err := Parse(fixture(t, "devnet-v0.1.json")); err == nil || !strings.Contains(err.Error(), "requires protocol version 2") {
		t.Fatalf("unexpected response to v1 manifest: %v", err)
	}
}
