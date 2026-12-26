package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func TestLiveInitialization(t *testing.T) {
	root := filepath.Join(t.TempDir(), "lab")
	chain, err := initialize(root, 26000, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	err = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0077 != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return fmt.Errorf("unexpected file mode for %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	genesis := read(filepath.Join(root, "node0", "config", "genesis.json"))
	doc, raw, err := qledger.ParseEngineGenesis(genesis)
	if err != nil {
		t.Fatal(err)
	}
	if doc.ChainID != chain || doc.GenesisTime.Nanosecond() != 0 || len(doc.Validators) != validators {
		t.Fatal("unexpected genesis")
	}
	owners := map[utxo.Hash]bool{}
	wallet := func(name string) utxo.Hash {
		t.Helper()
		data := read(filepath.Join(root, "coordinator", name))

		if len(data) != 32 {
			t.Fatalf("invalid wallet format for %s", name)
		}
		seed := [32]byte(data)
		pk, _ := mldsa65.NewKeyFromSeed(&seed)
		var packed [mldsa65.PublicKeySize]byte
		pk.Pack(&packed)
		owner := utxo.OwnerID(packed)
		if owners[owner] {
			t.Fatal("reused wallet")
		}
		owners[owner] = true
		return owner
	}
	keys := map[string]bool{}
	var grant utxo.Hash
	off := 44
	for i, v := range doc.Validators {
		if v.Power != 1 || i > 0 && bytes.Compare(doc.Validators[i-1].Address, v.Address) >= 0 {
			t.Fatal("invalid voting order or power")
		}
		keys[hex.EncodeToString(v.PubKey.Bytes())] = true
		off += mldsa65.PublicKeySize + 8
		owner := wallet(fmt.Sprintf("slot%d.seed", i))
		if i == 0 {
			grant = owner
		}
		if owner != utxo.Hash(raw[off:]) {
			t.Fatal("wrong payout owner", i)
		}
		off += 32
	}
	if !bytes.Equal(read(filepath.Join(root, "coordinator", "genesis.json")), genesis) || !bytes.Equal(read(filepath.Join(root, "coordinator", "manifest.bin")), raw) {
		t.Fatal("coordinator genesis mismatch")
	}
	for _, v := range doc.Validators {
		if owners[utxo.OwnerID([mldsa65.PublicKeySize]byte(v.PubKey.Bytes()))] {
			t.Fatal("consensus key reused")
		}
	}
	le := binary.LittleEndian
	if le.Uint32(raw[off:]) != 1 || raw[off+4] != byte(issuance.Mining) || utxo.Hash(raw[off+21:]) != grant || le.Uint64(raw[off+53:]) != 1 {
		t.Fatal("unexpected grant")
	}
	state, err := qledger.New(raw)
	if err != nil || state.Totals().Gross.QBTCString() != "100" {
		t.Fatal("unexpected genesis supply", err)
	}
	var peers [validators + 1]string
	for i := 0; i <= validators; i++ {
		home := filepath.Join(root, fmt.Sprintf("node%d", i))
		var id identity
		if err := json.Unmarshal(read(filepath.Join(home, "qnr2.json")), &id); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			peers = id.Peers
		}
		if !id.valid() || id.Index != i || id.Port != 26000 || id.Peers != peers || id.Chain != chain || !bytes.Equal(read(filepath.Join(home, "config", "genesis.json")), genesis) {
			t.Fatal("wrong node profile", i)
		}
		if i < validators {
			if !keys[id.Validator] {
				t.Fatal("wrong validator", i)
			}
			delete(keys, id.Validator)
		} else if _, err := os.Lstat(filepath.Join(home, "validator")); !os.IsNotExist(err) || id.Validator != "" {
			t.Fatal("observer has signing material")
		}
		path := filepath.Join(home, "data", "qnr2.db")
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		db, err := qledger.Open(path, raw)
		if err != nil {
			t.Fatal(err)
		}
		tip, _ := db.Tip()
		if closeErr := db.Close(); closeErr != nil || tip.Height() != 0 || tip.Totals() != state.Totals() {
			t.Fatal("unexpected initial database", err, closeErr)
		}
	}
	if _, err := initialize(root, 26000, 1, false); !errors.Is(err, os.ErrExist) {
		t.Fatal("existing root", err)
	}
}

func TestLiveInitBounds(t *testing.T) {
	root := filepath.Join(t.TempDir(), "lab")
	for _, port := range []int{1023, 65527} {
		if _, err := initialize(root, port, 1, false); err == nil {
			t.Fatal("invalid port", port)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("invalid init created root")
	}
}

func TestResidentIndexInit(t *testing.T) {
	for _, tc := range []storageProfile{
		{}, {resident: true}, {packed: true}, {resident: true, packed: true},
		{resident: true, packed: true, heightJournal: true},
	} {
		root := filepath.Join(t.TempDir(), "network")
		args := []string{"init", "--experimental", "--root", root, "--compact-validators"}
		if tc.heightJournal {
			// The dependent options can appear in either order.
			args = append(args, "--height-journal")
		}
		if tc.resident {
			args = append(args, "--resident-index")
		} else if tc.packed {
			args = append(args, "--resident-index=false")
		}
		if tc.packed {
			args = append(args, "--packed-journal")
		}
		if err := run(t.Context(), args); err != nil {
			t.Fatal(err)
		}
		if err := run(t.Context(), args); !errors.Is(err, os.ErrExist) {
			t.Fatal("overwrote an existing network", err)
		}
		manifest, err := os.ReadFile(filepath.Join(root, "coordinator", "manifest.bin"))
		if err != nil {
			t.Fatal(err)
		}
		for i := range 5 {
			path := filepath.Join(root, fmt.Sprintf("node%d", i), "data", "qnr2.db")
			db, err := qledger.Open(path, manifest)
			if err != nil {
				t.Fatal(err)
			}
			got := storageProfile{db.ResidentIndex(), db.PackedJournal(), db.HeightJournal()}
			if err := db.Close(); err != nil || got != tc {
				t.Fatalf("node %d: got %+v, expected %+v, close=%v", i, got, tc, err)
			}
		}
	}
	err := run(t.Context(), []string{"start", "--experimental", "--resident-index", "--home", "unused"})
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -resident-index") {
		t.Fatal("expected an init-only index flag", err)
	}
}

func TestPackedJournalInitOnly(t *testing.T) {
	root := filepath.Join(t.TempDir(), "network")
	for _, options := range [][]string{{"--packed-journal=false"}, {"--packed-journal", "--packed-journal"}} {
		args := append([]string{"init", "--experimental", "--root", root}, options...)
		if err := run(t.Context(), args); err == nil {
			t.Fatal("accepted ambiguous journal profile", options)
		}
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			t.Fatal("invalid journal option created files", err)
		}
	}
	err := run(t.Context(), []string{"start", "--experimental", "--packed-journal", "--home", "unused"})
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -packed-journal") {
		t.Fatal("expected an init-only journal flag", err)
	}
}

func TestHeightJournalInitOnly(t *testing.T) {
	root := filepath.Join(t.TempDir(), "network")
	const resident, packed, height = "--resident-index", "--packed-journal", "--height-journal"
	for _, options := range [][]string{
		{height}, {packed, height}, {resident, height},
		{resident + "=false", packed, height}, {resident, packed + "=false", height},
		{resident, packed, height + "=false"}, {resident, packed, height, height},
		{resident, packed, height, packed}, {resident, packed, height, resident},
		{resident + "=false", packed, height, resident},
	} {
		args := append([]string{"init", "--experimental", "--root", root}, options...)
		if err := run(t.Context(), args); err == nil {
			t.Fatal("accepted invalid storage profile", options)
		}
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			t.Fatal("invalid storage options created a network", err)
		}
	}
	err := run(t.Context(), []string{"start", "--experimental", height, "--home", "unused"})
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -height-journal") {
		t.Fatal("expected an init-only height journal flag", err)
	}
}
