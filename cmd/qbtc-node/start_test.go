package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	dbm "github.com/cometbft/cometbft-db"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const testPeer = "0123456789abcdef0123456789abcdef01234567@127.0.0.1:26658"

func TestStartRejectsInvalidConfiguration(t *testing.T) {
	for _, test := range []struct {
		name   string
		args   []string
		notice string
	}{
		{"missing peers", nil, "start requires"},
		{"bad peer", []string{"--peers", "not-a-peer"}, "invalid peer"},
		{"zero port", []string{"--peers", testPeer, "--rpc-listen", "127.0.0.1:0"}, "RPC listener"},
		{"scoped IPv6 P2P address", []string{"--peers", testPeer, "--p2p-listen", "[fe80::1%eth0]:26656"}, "P2P listener"},
		{"overlapping listeners", []string{"--peers", testPeer, "--p2p-listen", "0.0.0.0:26657"}, "must not overlap"},
		{"invalid log level", []string{"--peers", testPeer, "--log-level", "verbose"}, "invalid --log-level"},
		{"invalid genesis", []string{"--peers", testPeer}, "validate node genesis"},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			config := filepath.Join(home, "config")
			if err := os.MkdirAll(config, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(config, "genesis.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"start", "--home", home}, test.args...)
			var output bytes.Buffer
			err := run(t.Context(), args, nil, &output, io.Discard)
			if err == nil || !strings.Contains(err.Error(), test.notice) || output.Len() != 0 {
				t.Fatalf("unexpected start output %q and error %v", output.String(), err)
			}
			if _, err := os.Stat(filepath.Join(home, "data")); !os.IsNotExist(err) {
				t.Fatalf("invalid startup changed observer data directory: %v", err)
			}
		})
	}
}

func TestObserverIdentityPersistenceAndSigningGuard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node_key.json")
	key, err := loadNodeKey(path)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := loadNodeKey(path)
	if err != nil || reopened.ID() != key.ID() {
		t.Fatalf("observer identity did not survive reopen: %v", err)
	}
	id := observerIdentity{key.PubKey()}
	vote, proposal := &cmtproto.Vote{}, &cmtproto.Proposal{}
	if id.SignVote("qbtc-test", vote) == nil || id.SignProposal("qbtc-test", proposal) == nil ||
		len(vote.Signature) != 0 || len(proposal.Signature) != 0 {
		t.Fatal("observer identity signed a consensus message")
	}

	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadNodeKey(path); err == nil {
		t.Fatal("observer accepted a publicly readable key file")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadNodeKey(path); err == nil {
		t.Fatal("observer accepted an invalid existing key")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{}" {
		t.Fatalf("observer replaced its invalid existing key: %v", err)
	}
}

func TestStartRejectsLegacyConsensusBeforeOpeningLedgerOrSigner(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, "config")
	data := filepath.Join(home, "data")
	if err := os.MkdirAll(config, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../genesis/testdata/devnet-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := genesis.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	doc := manifest.CometGenesis()
	encoded, err := cmtjson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "genesis.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	// Model an old consensus store even if its application ledger is absent.
	doc.ConsensusParams.Version.App = 1
	legacy, err := cmtjson.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	db, err := dbm.NewGoLevelDB("state", data)
	if err != nil {
		t.Fatal(err)
	}
	updateErr := db.SetSync([]byte("genesisDoc"), legacy)
	closeErr := db.Close()
	if updateErr != nil || closeErr != nil {
		t.Fatalf("write legacy consensus DB: %v, close: %v", updateErr, closeErr)
	}
	args := []string{"start", "--home", home, "--peers", testPeer, "--validator"}
	if err := run(t.Context(), args, nil, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "different network or application version") {
		t.Fatalf("unexpected response to legacy consensus state: %v", err)
	}
	for _, path := range []string{filepath.Join(data, "utxo.db"), filepath.Join(config, "node_key.json")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("legacy startup touched %s: %v", path, err)
		}
	}
}
