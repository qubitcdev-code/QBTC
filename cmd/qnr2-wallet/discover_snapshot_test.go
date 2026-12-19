package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func pagedManifest(t *testing.T) []byte {
	t.Helper()
	// Expand the public fixture's first grant to 17 distinct outpoints
	// and preserve its second, locked grant to another owner.
	fixture := walletManifest(t)
	const size = 57
	off := len(fixture) - 2*size
	manifest := binary.LittleEndian.AppendUint32(bytes.Clone(fixture[:off-4]), 18)
	manifest = append(manifest, bytes.Repeat(fixture[off:off+size], 17)...)
	return append(manifest, fixture[off+size:]...)
}

// Exercise the real snapshot reader, the standard input command and a
// reopen between pages. Compare to the original application's full scan
// and its signed point proofs, independently of the exported coin map.
func TestDiscoverSignedSnapshot(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	manifest := pagedManifest(t)
	path := filepath.Join(dir, "manifest.bin")
	must(t, os.WriteFile(path, manifest, 0600))
	doc, err := qledger.EngineGenesis(manifest)
	must(t, err)
	chain, err := sm.MakeGenesisState(doc)
	must(t, err)
	chain.Version.Consensus.App = qledger.AppVersion
	raw, err := cmtjson.Marshal(doc)
	must(t, err)
	app, err := qledger.OpenApplication(filepath.Join(dir, "ledger.db"), raw)
	must(t, err)
	defer app.Close()
	params := doc.ConsensusParams.ToProto()
	_, err = app.InitChain(ctx, &abci.RequestInitChain{ChainId: doc.ChainID, Time: doc.GenesisTime, InitialHeight: 1,
		AppStateBytes: doc.AppState, Validators: types.TM2PB.ValidatorUpdates(chain.Validators), ConsensusParams: &params})
	must(t, err)
	genesis, _ := app.Store().Tip()
	network := genesis.NetworkID()
	spent := utxo.Outpoint{TxID: sha256.Sum256(append(append([]byte("QBTC/QNR2/grant\x00"), network[:]...), 0, 0, 0, 0))}
	grant, err := app.Store().Lookup(spent)
	must(t, err)
	_, key := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	signed, err := qledger.SignOne(key, network, spent, grant, grant.Owner, utxo.AmountFromUint64(8))
	must(t, err)
	// Earn rewards in block 2. Claim ten atoms at height 3, paying one
	// atom to create a nine-atom output locked until height 4.
	target := utxo.AmountFromUint64(10)
	claim, err := qclaims.Sign(key, network, 0, utxo.Amount{}, target)
	must(t, err)
	claimBody := claim[:len(claim)-mldsa65.PublicKeySize-mldsa65.SignatureSize]
	claimed := utxo.Outpoint{TxID: sha256.Sum256(append([]byte("QBTC/QNR2/claim-id\x00"), claimBody...))}
	var result *abci.ResponseFinalizeBlock
	var id [32]byte
	for i, txs := range [][][]byte{{signed}, nil, {claim}} {
		id = sha256.Sum256([]byte(fmt.Sprintf("wallet snapshot fixture %d", i)))
		req := &abci.RequestFinalizeBlock{Height: int64(i + 1), Time: doc.GenesisTime.Add(time.Duration(i) * time.Second),
			Hash: id[:], ProposerAddress: doc.Validators[0].Address, NextValidatorsHash: chain.Validators.Hash(), Txs: txs}
		if i > 0 {
			for _, v := range genesis.Validators() {
				req.DecidedLastCommit.Votes = append(req.DecidedLastCommit.Votes, abci.VoteInfo{
					Validator: abci.Validator{Address: v.Address[:], Power: v.Power}, BlockIdFlag: cmt.BlockIDFlagCommit,
				})
			}
		}
		result, err = app.FinalizeBlock(ctx, req)
		must(t, err)
		_, err = app.Commit(ctx, &abci.RequestCommit{})
		must(t, err)
	}
	state, _ := app.Store().Tip()
	unclaimed := state.Validators()[2].Owner
	if state.Counters().Redeemed[0] != target || state.Totals().Rewards[0].Cmp(target) <= 0 ||
		state.Totals().Rewards[2].IsZero() || !state.Counters().Redeemed[2].IsZero() {
		t.Fatal("fixture must have both partial and unclaimed rewards")
	}
	successor := signWalletHeader(t, doc, &types.Header{
		Version: chain.Version.Consensus, ChainID: doc.ChainID, Height: 4, Time: doc.GenesisTime.Add(3 * time.Second),
		LastBlockID:    types.BlockID{Hash: id[:], PartSetHeader: types.PartSetHeader{Total: 1, Hash: make([]byte, 32)}},
		ValidatorsHash: chain.Validators.Hash(), NextValidatorsHash: chain.Validators.Hash(), ConsensusHash: chain.ConsensusParams.Hash(),
		AppHash: result.AppHash, LastResultsHash: sm.TxResultsHash(result.TxResults), DataHash: types.Txs{}.Hash(),
		LastCommitHash: make([]byte, 32), EvidenceHash: make([]byte, 32), ProposerAddress: doc.Validators[0].Address,
	})
	file := filepath.Join(dir, "snapshot.bin")
	pin, err := app.ExportSnapshot(file, &successor)
	must(t, err)
	light, err := qledger.NewLight(manifest)
	must(t, err)
	totals, err := app.Store().Balances()
	must(t, err)
	if len(totals) != 2 || totals[grant.Owner].String() != "1701" || !totals[unclaimed].IsZero() {
		t.Fatal("unexpected independent scan", totals)
	}

	t.Run("Paged", func(t *testing.T) {
		paged := filepath.Join(dir, "paged.snap")
		v3, err := app.ExportPagedSnapshot(paged, &successor)
		must(t, err)
		legacy := snapshotSource{path: file, pin: hex.EncodeToString(pin[:])}
		current := snapshotSource{path: paged, pin: hex.EncodeToString(v3[:])}
		// Reopen the same wallet for every page. Both files certify the
		// same block, so only the exact file pin distinguishes the cursors.
		init := true
		read := func(src snapshotSource, req request, foreign string) ownerPage {
			t.Helper()
			w, err := openWallet(observer, path, fmt.Sprintf("%x", sha256.Sum256(manifest)), filepath.Join(dir, "paged-state"), init, src)
			must(t, err)
			init = false
			defer w.Close()
			if foreign != "" {
				wrong := req
				wrong.Cursor = foreign
				if _, err := w.execute(t.Context(), wrong); !errors.Is(err, errRequest) {
					t.Fatal("accepted a continuation from the other format", err)
				}
			}
			out, err := w.execute(t.Context(), req)
			must(t, err)
			p := out.(ownerPage)
			if !p.Historical || p.SnapshotSHA256 != src.pin || p.Owner != req.Owner || p.checkpoint != checkpointOf(&successor) {
				t.Fatal("incorrect snapshot identity", p)
			}
			return p
		}
		for owner, count := range map[utxo.Hash]int{grant.Owner: 18, state.Validators()[1].Owner: 1, unclaimed: 0} {
			left := request{Method: "discover", Owner: fmt.Sprintf("%x", owner), MinHeight: "3"}
			right := left
			for offset := 0; offset < max(1, count); offset += 16 {
				x, y := read(legacy, left, right.Cursor), read(current, right, left.Cursor)
				left.Cursor, right.Cursor = x.NextCursor, y.NextCursor
				more := offset+16 < count
				if (left.Cursor != "") != more || (right.Cursor != "") != more || more && left.Cursor == right.Cursor {
					t.Fatal("incorrect file-specific continuation")
				}
				x.NextCursor, y.NextCursor, x.SnapshotSHA256, y.SnapshotSHA256 = "", "", "", ""
				if !reflect.DeepEqual(x, y) || x.Offset != offset || x.TotalOutputs != count || x.Coins == nil ||
					len(x.Coins) != min(16, count-offset) || x.TotalAtoms != totals[owner].String() || x.TotalQBTC != totals[owner].QBTCString() {
					t.Fatal("owner pages differ across formats", x, y)
				}
			}
		}
	})

	// Opening and reopening historical discovery must not require scratch
	// storage. The separate durable wallet checkpoint remains writable.
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
	args := []string{"--experimental", "--rpc", observer, "--manifest", path, "--pin", fmt.Sprintf("%x", sha256.Sum256(manifest)),
		"--state", filepath.Join(dir, "state"), "--snapshot", file, "--snapshot-pin", hex.EncodeToString(pin[:]), "--init"}
	for owner, total := range totals {
		req := request{Method: "discover", Owner: hex.EncodeToString(owner[:]), MinHeight: "3"}
		seen := make(map[utxo.Outpoint]bool)
		var sum utxo.Amount
		for {
			data, err := json.Marshal(req)
			must(t, err)
			var output bytes.Buffer
			must(t, run(ctx, args, bytes.NewReader(data), &output))
			if args[len(args)-1] == "--init" {
				args = args[:len(args)-1]
			}
			var page ownerPage
			must(t, json.Unmarshal(output.Bytes(), &page))
			if page.Offset != len(seen) || page.TotalAtoms != total.String() || page.checkpoint != checkpointOf(&successor) ||
				!page.Historical || page.Owner != req.Owner || page.SnapshotSHA256 != hex.EncodeToString(pin[:]) {
				t.Fatal("wrong snapshot page", page)
			}
			var points []string
			for _, coin := range page.Coins {
				points = append(points, coin.Point)
			}
			batch, err := parsePoints(points)
			must(t, err)
			encoded, err := qledger.EncodePoints(batch)
			must(t, err)
			proof, err := app.Query(ctx, &abci.RequestQuery{Path: qledger.UTXOPath, Height: 3, Prove: true, Data: encoded})
			must(t, err)
			coins, err := light.VerifyCoins(batch, proof, &successor)
			must(t, err)
			for i, coin := range coins {
				point := batch[i]
				if seen[point] || point == spent || coin == nil || coin.Owner != owner || page.Coins[i].Atoms != coin.Value.String() ||
					page.Coins[i].First != fmt.Sprint(coin.First) {
					t.Fatal("unproven or duplicate output", point)
				}
				if point == claimed && (coin.Owner != grant.Owner || coin.Value.String() != "9" || coin.First != 4) {
					t.Fatal("wrong claim amount, owner or maturity", coin)
				}
				seen[point] = true
				sum, err = sum.Add(coin.Value)
				must(t, err)
			}
			if page.NextCursor == "" {
				if page.TotalOutputs != len(seen) || sum != total || (owner == grant.Owner && !seen[claimed]) {
					t.Fatal("incomplete snapshot")
				}
				break
			}
			req.Cursor = page.NextCursor
		}
	}
	data, err := json.Marshal(request{Method: "discover", Owner: hex.EncodeToString(unclaimed[:]), MinHeight: "3"})
	must(t, err)
	var output bytes.Buffer
	must(t, run(ctx, args, bytes.NewReader(data), &output))
	var empty ownerPage
	must(t, json.Unmarshal(output.Bytes(), &empty))
	if empty.TotalOutputs != 0 || empty.TotalAtoms != "0" || empty.TotalQBTC != "0" ||
		empty.Coins == nil || len(empty.Coins) != 0 || empty.NextCursor != "" || empty.checkpoint != checkpointOf(&successor) {
		t.Fatal("unredeemed rewards appeared as wallet outputs", empty)
	}
}
