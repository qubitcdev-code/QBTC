package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/p2p"
	pb "github.com/cometbft/cometbft/proto/tendermint/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
)

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	requireOK(t, err)
	return data
}

func testHomes(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "lab")
	_, err := initialize(root, strings.Repeat("01", 32)+","+strings.Repeat("02", 32), 28656)
	requireOK(t, err)
	return root
}

func TestLabProvisioning(t *testing.T) {
	root := filepath.Join(t.TempDir(), "lab")
	owner := strings.Repeat("01", 32)
	if run(t.Context(), []string{"init", "--root", root, "--owner", owner}) == nil {
		t.Fatal("missing opt-in")
	}
	for _, bad := range []string{"", owner + "," + owner, "gg", strings.ToUpper(strings.Repeat("ab", 32))} {
		if _, err := initialize(root, bad, 28656); err == nil {
			t.Fatal("accepted invalid owners")
		}
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatal("created invalid network")
	}
	a, b := testHomes(t), testHomes(t)
	path := func(root string) string { return filepath.Join(root, "node0", "config", "genesis.json") }
	raw := read(t, path(a))
	if _, err := initialize(a, owner, 28656); err == nil || !bytes.Equal(read(t, path(a)), raw) {
		t.Fatal("replaced provisioned network")
	}
	first, err := assetlab.ParseEngineGenesis(raw)
	requireOK(t, err)
	second, err := assetlab.ParseEngineGenesis(read(t, path(b)))
	requireOK(t, err)
	if first.ChainID() == second.ChainID() || len(first.Allocations()) != 2 {
		t.Fatal("expected fresh networks with two allocations")
	}
	for i, output := range first.Allocations() {
		if output.Amount != utxo.AmountFromUint64(100) || !bytes.Equal(output.OwnerID[:], bytes.Repeat([]byte{byte(i + 1)}, 32)) {
			t.Fatal("unexpected test funding or allocation order")
		}
	}
	for _, x := range first.CometGenesis().Validators {
		for _, y := range second.CometGenesis().Validators {
			if x.PubKey.Equals(y.PubKey) {
				t.Fatal("reused validator")
			}
		}
	}
	if run(t.Context(), []string{"start", "--home", filepath.Join(a, "node0")}) == nil {
		t.Fatal("started without opt-in")
	}
}

func TestLabRefusesMismatchedHome(t *testing.T) {
	for _, tc := range []string{"missing record", "foreign chain", "wrong peer", "wrong validator", "missing ledger", "foreign ledger", "foreign schema", "missing state", "changed cached time", "observer with signer", "regression"} {
		t.Run(tc, func(t *testing.T) {
			root := testHomes(t)
			home := filepath.Join(root, "node0")
			if tc == "observer with signer" {
				home = filepath.Join(root, "node4")
			}
			file := func(name string) string { return filepath.Join(home, name) }
			replace := func(path, other string) { requireOK(t, os.WriteFile(file(path), read(t, other), 0600)) }
			switch tc {
			case "missing record":
				requireOK(t, os.Remove(file("qal1.json")))
			case "foreign chain":
				replace("config/genesis.json", filepath.Join(testHomes(t), "node1/config/genesis.json"))
			case "wrong peer":
				replace("config/node_key.json", filepath.Join(root, "node1/config/node_key.json"))
			case "wrong validator":
				replace("validator/key.json", filepath.Join(root, "node1/validator/key.json"))
			case "missing ledger":
				requireOK(t, os.Remove(file("data/qal1.db")))
			case "foreign ledger":
				replace("data/qal1.db", filepath.Join(testHomes(t), "node1/data/qal1.db"))
			case "foreign schema":
				requireOK(t, os.WriteFile(file("data/qal1.db"), []byte("not a ledger"), 0600))
			case "missing state":
				requireOK(t, os.Remove(file("validator/state.json")))
			case "observer with signer":
				requireOK(t, os.Mkdir(file("validator"), 0700))
			case "regression":
				requireOK(t, os.WriteFile(file("position.json"), []byte("[1,0,2]"), 0600))
			case "changed cached time":
				m, err := assetlab.ParseEngineGenesis(read(t, file("config/genesis.json")))
				requireOK(t, err)
				doc := m.CometGenesis()
				doc.GenesisTime = doc.GenesisTime.Add(time.Second)
				raw, err := cmtjson.Marshal(doc)
				requireOK(t, err)
				db, err := dbm.NewGoLevelDB("state", file("data"))
				requireOK(t, err)
				requireOK(t, db.SetSync([]byte("genesisDoc"), raw))
				requireOK(t, db.Close())
			}
			original, _ := os.ReadFile(file("validator/state.json"))
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			err := (labNetwork{}).start(ctx, home)
			if err == nil || ctx.Err() != nil {
				t.Fatalf("unexpected start: %v", err)
			}
			if tc == "changed cached time" && !strings.Contains(err.Error(), "cached genesis") {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(file("validator/state.json"))
			if !bytes.Equal(original, after) {
				t.Fatal("modified signer state")
			}
			if tc == "missing ledger" {
				if _, err = os.Stat(file("data/qal1.db")); !os.IsNotExist(err) {
					t.Fatal("recreated missing ledger")
				}
			}
		})
	}
}

func TestLabSigningPosition(t *testing.T) {
	home := filepath.Join(testHomes(t), "node0")
	var id identity
	requireOK(t, readRecord(filepath.Join(home, "qal1.json"), &id))
	m, err := assetlab.ParseEngineGenesis(read(t, filepath.Join(home, "config/genesis.json")))
	requireOK(t, err)
	peer, err := p2p.LoadNodeKey(filepath.Join(home, "config/node_key.json"))
	requireOK(t, err)
	open := func() *guardedSigner {
		signer, err := loadSigner(home, id, m.CometGenesis(), peer.PubKey())
		requireOK(t, err)
		return signer.(*guardedSigner)
	}
	s := open()
	vote := pb.Vote{Type: pb.PrevoteType, Height: 1, Timestamp: time.Now().UTC()}
	requireOK(t, s.SignVote(id.Chain, &vote))
	floor := filepath.Join(home, "position.json")
	requireOK(t, os.WriteFile(floor, []byte("[0,0,0]"), 0600))
	s = open()
	if string(read(t, floor)) != "[1,0,2]" {
		t.Fatal("did not recover durable signer position")
	}
	requireOK(t, os.Remove(floor))
	requireOK(t, os.Mkdir(floor, 0700))
	vote.Height = 2
	vote.Signature = nil
	if s.SignVote(id.Chain, &vote) == nil || len(vote.Signature) > 0 {
		t.Fatal("exposed signature after failed position write")
	}
	requireOK(t, os.Remove(floor))
	if s.SignVote(id.Chain, &vote) == nil || len(vote.Signature) > 0 {
		t.Fatal("continued after failed write")
	}
}
