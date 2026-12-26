package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestLiveEvidence(t *testing.T) {
	// Reuse only the public fixture validators. Replace payout owners and
	// create the coordinator files outside the evidence directory.
	raw, err := os.ReadFile("../../docs/protocol/testdata/native-v1/vectors.json")
	must(t, err)
	var fixture struct{ Manifest string }
	must(t, json.Unmarshal(raw, &fixture))
	m, err := hex.DecodeString(fixture.Manifest)
	must(t, err)
	copy(m, "QNR2")
	dir, keys := t.TempDir(), t.TempDir()
	const size = ml.PubKeySize + 8 + 32
	m = m[:44+4*size+4+57]
	m[44+4*size] = 1
	for i := range 4 {
		seed := [32]byte{byte(i + 64)}
		pk, _ := mldsa65.NewKeyFromSeed(&seed)
		owner := utxo.OwnerID([mldsa65.PublicKeySize]byte(pk.Bytes()))
		copy(m[44+(i+1)*size-32:], owner[:])
		if i == 0 {
			copy(m[44+4*size+4+17:], owner[:])
		}
		must(t, os.WriteFile(filepath.Join(keys, "slot"+string(rune('0'+i))+".seed"), seed[:], 0600))
	}
	must(t, os.WriteFile(filepath.Join(dir, "manifest.bin"), m, 0600))
	doc, err := qledger.EngineGenesis(m)
	must(t, err)
	db, err := qledger.Open(filepath.Join(t.TempDir(), "ledger.db"), m)
	must(t, err)
	defer db.Close()
	state, root := db.Tip()
	chain, err := sm.MakeGenesisState(doc)
	must(t, err)
	chain.Version.Consensus.App = qledger.AppVersion
	chain.AppHash = root[:]
	chain.LastResultsHash = sm.TxResultsHash(nil)
	r := replay{doc: doc, db: db, results: chain.LastResultsHash}
	var w workload
	must(t, w.init(keys, state))
	var archive bytes.Buffer
	var blocks []*types.Block
	last := &types.Commit{}
	for h := int64(1); h <= 6; h++ {
		var txs []types.Tx
		if h < 6 {
			raw, err := w.next(db)
			must(t, err)
			txs = []types.Tx{raw}
		}
		block, err := chain.MakeBlock(h, txs, last, nil, doc.Validators[0].Address)
		must(t, err)
		parts, err := block.MakePartSet(types.BlockPartSizeBytes)
		must(t, err)
		last = &types.Commit{Height: h, BlockID: types.BlockID{Hash: block.Hash(), PartSetHeader: parts.Header()}, Signatures: make([]types.CommitSig, 4)}
		for j := range 4 {
			seed := [32]byte{byte(j + 11)}
			sk, err := ml.GenPrivKeyFromSeed(seed[:])
			must(t, err)
			for i, v := range doc.Validators {
				if bytes.Equal(v.Address, sk.PubKey().Address()) {
					last.Signatures[i] = types.CommitSig{BlockIDFlag: types.BlockIDFlagCommit, ValidatorAddress: v.Address, Timestamp: block.Time.Add(time.Second)}
					last.Signatures[i].Signature, err = sk.Sign(last.VoteSignBytes(doc.ChainID, int32(i)))
					must(t, err)
				}
			}
		}
		d := decision{Block: block, Commit: last}
		b, err := r.check(d)
		must(t, err)
		blocks = append(blocks, block)
		if h == 6 {
			for i := range 5 {
				must(t, save(filepath.Join(dir, "node"+string(rune('0'+i))+".json"), d))
			}
			break
		}
		data, err := cmtjson.Marshal(d)
		must(t, err)
		archive.Write(data)
		archive.WriteByte('\n')
		must(t, r.apply(b, d))
		_, next := db.Tip()
		chain.LastBlockID, chain.LastBlockHeight, chain.LastBlockTime = last.BlockID, h, block.Time
		chain.LastValidators = chain.Validators
		chain.AppHash, chain.LastResultsHash = next[:], r.results
	}
	report, err := r.report(last.BlockID.Hash)
	must(t, err)
	// Exercise the high-rate report format on this short signed history.
	ordered := r
	ordered.offerRate = highRate
	bound, err := ordered.report(last.BlockID.Hash)
	must(t, err)
	if bytes.Contains(report, []byte("journal_chain")) || !bytes.Contains(bound, []byte("journal_chain")) {
		t.Fatal("wrong ordered replay report format")
	}
	write := func(file string, data []byte) { must(t, os.WriteFile(filepath.Join(dir, file), data, 0600)) }
	write("report.json", report)
	write("blocks.jsonl", archive.Bytes())
	verify := func() error { return run([]string{"verify", dir}) }
	must(t, verify())
	// The driver and independent replay compute the correct root but
	// neither records the ABCI decisions required of a durable replica.
	for _, tc := range []struct {
		mode, replica string
	}{
		{"sustain", "replica"},
		{"sustain-resident", "replica-resident"},
		{"verify-sustain", "replica"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			store, err := openReplay(tc.mode, path, m)
			must(t, err)
			if store.ResidentIndex() != (tc.mode == "sustain-resident") || store.PackedJournal() || store.HeightJournal() {
				t.Fatal("wrong replay storage profile")
			}
			live := replay{doc: doc, db: store, results: sm.TxResultsHash(nil)}
			got, err := live.verify(dir)
			must(t, err)
			must(t, store.Close())
			if !bytes.Equal(got, report) {
				t.Fatal("storage changed the signed execution report")
			}
			if run([]string{tc.replica, dir, path}) == nil {
				t.Fatal("accepted a pure replay store without ABCI decisions")
			}
		})
	}
	// All layouts have identical signed checkpoints. The durable marker
	// must still match the requested profile for both report formats.
	for _, mode := range replicaProfiles {
		t.Run(mode, func(t *testing.T) {
			checkABCIReplica(t, dir, m, doc, blocks, bound, mode)
		})
	}
	write("report.json", []byte("{}"))
	if verify() == nil {
		t.Fatal("accepted altered accounting")
	}
	write("report.json", report)
	write("blocks.jsonl", archive.Bytes()[bytes.IndexByte(archive.Bytes(), '\n')+1:])
	if verify() == nil {
		t.Fatal("accepted missing block")
	}
	write("blocks.jsonl", archive.Bytes())
	var successor decision
	must(t, load(filepath.Join(dir, "node4.json"), &successor))
	successor.Commit.Signatures[3].Signature[0] ^= 1
	must(t, save(filepath.Join(dir, "node4.json"), successor))
	if verify() == nil {
		t.Fatal("accepted corrupted signature")
	}
	must(t, save(filepath.Join(dir, "node4.json"), decision{Block: nil, Commit: last}))
	if verify() == nil {
		t.Fatal("accepted missing successor")
	}
}

var replicaProfiles = [...]string{
	"replica", "replica-resident", "replica-packed", "replica-resident-packed", "replica-resident-packed-height",
}

func checkReplicaModes(t *testing.T, dir, path, mode, suffix string) {
	t.Helper()
	for _, other := range replicaProfiles {
		err := run([]string{other + suffix, dir, path})
		if other == mode {
			must(t, err)
		} else if err == nil || !strings.Contains(err.Error(), "unexpected replica storage profile") {
			t.Fatalf("expected storage mismatch for %s on %s, got %v", other+suffix, mode, err)
		}
	}
}

func checkABCIReplica(t *testing.T, dir string, manifest []byte, doc *types.GenesisDoc, blocks []*types.Block, bound []byte, mode string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "replica.db")
	if run([]string{mode, dir, path}) == nil {
		t.Fatal("accepted a missing replica")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("replica audit created a ledger", err)
	}
	if mode == "replica-resident-packed-height" {
		db, err := qledger.CreateHeightJournal(path, manifest)
		must(t, err)
		must(t, db.Close())
	} else if strings.HasSuffix(mode, "-packed") {
		db, err := qledger.CreatePacked(path, manifest, mode == "replica-resident-packed")
		must(t, err)
		must(t, db.Close())
	} else if mode == "replica-resident" {
		db, err := qledger.CreateResident(path, manifest)
		must(t, err)
		must(t, db.Close())
	}
	raw, err := cmtjson.Marshal(doc)
	must(t, err)
	app, err := qledger.OpenApplication(path, raw)
	must(t, err)
	ctx := t.Context()
	chain, err := sm.MakeGenesisState(doc)
	must(t, err)
	params := doc.ConsensusParams.ToProto()
	_, err = app.InitChain(ctx, &abci.RequestInitChain{
		Time: doc.GenesisTime, ChainId: doc.ChainID, InitialHeight: 1, AppStateBytes: doc.AppState,
		Validators: types.TM2PB.ValidatorUpdates(chain.Validators), ConsensusParams: &params,
	})
	must(t, err)
	for i, b := range blocks[:len(blocks)-1] {
		req := &abci.RequestFinalizeBlock{
			Hash: b.Hash(), Height: b.Height, Time: b.Time, Txs: b.Txs.ToSliceOfBytes(),
			NextValidatorsHash: b.NextValidatorsHash, ProposerAddress: b.ProposerAddress,
			Misbehavior: b.Evidence.Evidence.ToABCI(), DecidedLastCommit: sm.BuildLastCommitInfo(b, chain.Validators, 1),
		}
		_, err = app.FinalizeBlock(ctx, req)
		must(t, err)
		_, err = app.Commit(ctx, &abci.RequestCommit{})
		must(t, err)
		receipt, err := app.CheckDecision(req)
		must(t, err)
		next := blocks[i+1]
		if !bytes.Equal(receipt.AppHash, next.AppHash) || !bytes.Equal(sm.TxResultsHash(receipt.TxResults), next.LastResultsHash) {
			t.Fatalf("wrong committed ABCI receipt at height %d", b.Height)
		}
	}
	must(t, app.Close())
	checkReplicaModes(t, dir, path, mode, "")
	if mode == "replica" && run([]string{mode, dir, path, strings.Repeat("0", 64)}) == nil {
		t.Fatal("accepted an explicit zero snapshot pin")
	}
	if mode != "replica" && run([]string{mode, dir, path, strings.Repeat("f", 64)}) == nil {
		t.Fatal("accepted a snapshot pin for an incompatible physical layout")
	}
	checkOrderedReceipt(t, dir, path, mode, bound)
}
