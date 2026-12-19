//go:build snapshot_scale

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/gogoproto/proto"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

// This offline test uses public fixture keys. Only the current and previous
// CometBFT blocks stay in memory. The full ABCI journal lives in a test home.
func TestLargeSnapshotWallet(t *testing.T) {
	count, version := 396_000, 2
	if testing.Short() {
		count, version = 256, 1
	}
	const grant, fee = 10_000_000, 8
	dir, started := t.TempDir(), time.Now()
	path := func(name string) string { return filepath.Join(dir, name) }
	manifest := walletManifest(t)
	// Change only the first grant's value. Keep the second owner's lock.
	binary.LittleEndian.PutUint64(manifest[len(manifest)-2*57+1:], grant)
	must(t, os.WriteFile(path("manifest"), manifest, 0600))
	doc, err := qledger.EngineGenesis(manifest)
	must(t, err)
	genesis, err := cmtjson.Marshal(doc)
	must(t, err)
	chain, err := sm.MakeGenesisState(doc)
	must(t, err)
	full, err := qledger.OpenApplication(path("full.db"), genesis)
	must(t, err)
	defer full.Close()
	params := doc.ConsensusParams.ToProto()
	init, err := full.InitChain(t.Context(), &abci.RequestInitChain{
		ChainId: doc.ChainID, Time: doc.GenesisTime, InitialHeight: 1, AppStateBytes: doc.AppState,
		Validators: types.TM2PB.ValidatorUpdates(chain.Validators), ConsensusParams: &params,
	})
	must(t, err)
	chain.Version.Consensus.App = qledger.AppVersion
	chain.AppHash, chain.LastResultsHash = init.AppHash, sm.TxResultsHash(nil)
	keys := make(map[string]ml.PrivKey)
	for i := range 4 {
		seed := [ml.SeedSize]byte{byte(11 + i)}
		key, err := ml.GenPrivKeyFromSeed(seed[:])
		must(t, err)
		keys[string(key.PubKey().Address())] = key
	}
	_, key := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	initial, _ := full.Store().Tip()
	net := initial.NetworkID()
	point := utxo.Outpoint{TxID: sha256.Sum256(append(append([]byte("QBTC/QNR2/grant\x00"), net[:]...), 0, 0, 0, 0))}
	coin, err := full.Store().Lookup(point)
	must(t, err)
	commit := &types.Commit{}
	var prev *types.Block
	finalize := func(app *qledger.Application, b *types.Block) *abci.ResponseFinalizeBlock {
		t.Helper()
		result, err := app.FinalizeBlock(t.Context(), &abci.RequestFinalizeBlock{
			Hash: b.Hash(), Height: b.Height, Time: b.Time, Txs: b.Txs.ToSliceOfBytes(),
			ProposerAddress: b.ProposerAddress, NextValidatorsHash: b.NextValidatorsHash,
			DecidedLastCommit: sm.BuildLastCommitInfo(b, chain.Validators, 1),
		})
		must(t, err)
		_, err = app.Commit(t.Context(), &abci.RequestCommit{})
		must(t, err)
		return result
	}
	advance := func(n int) *abci.ResponseFinalizeBlock {
		t.Helper()
		h := chain.LastBlockHeight + 1
		txs := make(types.Txs, n)
		for i := range txs {
			raw, err := qledger.SignOne(key, net, point, coin, coin.Owner, utxo.AmountFromUint64(fee))
			must(t, err)
			txs[i] = raw
			body := raw[:len(raw)-mldsa65.PublicKeySize-mldsa65.SignatureSize]
			point.TxID = sha256.Sum256(append([]byte("QBTC/QNR2/tx\x00"), body...))
			coin.Value, err = coin.Value.Sub(utxo.AmountFromUint64(fee))
			must(t, err)
			coin.First = h
		}
		b, err := chain.MakeBlock(h, txs, commit, nil, doc.Validators[(h-1)%4].Address)
		must(t, err)
		parts, err := b.MakePartSet(types.BlockPartSizeBytes)
		must(t, err)
		commit = &types.Commit{Height: h, BlockID: types.BlockID{Hash: b.Hash(), PartSetHeader: parts.Header()},
			Signatures: make([]types.CommitSig, 4)}
		for i, v := range doc.Validators {
			commit.Signatures[i] = types.CommitSig{BlockIDFlag: types.BlockIDFlagCommit,
				Timestamp: b.Time.Add(time.Second), ValidatorAddress: v.Address}
			commit.Signatures[i].Signature, err = keys[string(v.Address)].Sign(commit.VoteSignBytes(doc.ChainID, int32(i)))
			must(t, err)
		}
		_, err = qledger.VerifyBlock(doc, prev, b, commit)
		must(t, err)
		result := finalize(full, b)
		chain.LastBlockID, chain.LastBlockHeight, chain.LastBlockTime = commit.BlockID, h, b.Time
		chain.LastValidators, chain.AppHash, chain.LastResultsHash = chain.Validators, result.AppHash, sm.TxResultsHash(result.TxResults)
		prev = b
		return result
	}
	for left := count; left > 0; left -= utxo.MaxBlockInputs {
		advance(min(left, utxo.MaxBlockInputs))
		if prev.Height%1024 == 0 {
			t.Logf("committed_height=%d elapsed=%v", prev.Height, time.Since(started))
		}
	}
	h, basePoint, baseCoin := chain.LastBlockHeight, point, coin
	base, baseRoot := full.Store().Tip()
	balances, err := full.Store().Balances()
	must(t, err)
	if len(balances) != 2 || balances[coin.Owner] != utxo.AmountFromUint64(uint64(grant-fee*count)) ||
		balances[initial.Validators()[1].Owner] != utxo.AmountFromUint64(1) {
		t.Fatal("wrong full journal balances", balances)
	}
	want := advance(1)
	successor := &types.SignedHeader{Header: &prev.Header, Commit: commit}
	// One permanent ID per transfer, two grant IDs, two live coins and one header.
	t.Logf("transfers=%d height=%d expected_records=%d app_hash=%x build=%v", count, h, count+5, []byte(successor.AppHash), time.Since(started))
	file := path("base.snap")
	started = time.Now()
	pin, err := full.ExportSnapshot(file, successor)
	must(t, err)
	fullTip, fullRoot := full.Store().Tip()
	must(t, full.Close())
	// Pin captured from the original version 1 writer before introducing version 2.
	const shortPin = "ae13f341bf09418c78ec9e9ece7c28b3ba0951156bd013fdd48b14423c1d2bfb"
	if testing.Short() && fmt.Sprintf("%x", pin) != shortPin {
		t.Fatal("version 1 fixture changed")
	}
	size := func(file string) int64 {
		info, err := os.Stat(file)
		must(t, err)
		return info.Size()
	}
	t.Logf("version=%d snapshot_bytes=%d sha256=%x export=%v", version, size(file), pin, time.Since(started))

	// Check the signed execution at H. The full tip already spent the
	// original output at H+1 and cannot supply the historical balance.
	started = time.Now()
	inspection, err := qledger.InspectSnapshot(path("manifest"), file, sha256.Sum256(manifest), pin)
	must(t, err)
	if inspection.Height != h || inspection.SuccessorHeight != h+1 || inspection.Chain != doc.ChainID ||
		inspection.Root != fmt.Sprintf("%x", baseRoot) || inspection.Root != fmt.Sprintf("%x", []byte(successor.AppHash)) ||
		inspection.Results != fmt.Sprintf("%x", []byte(successor.LastResultsHash)) ||
		inspection.SHA != fmt.Sprintf("%x", pin) || inspection.Version != version || inspection.LiveCoins != 2 ||
		inspection.IDs != count+2 || inspection.Records != count+5 || int64(inspection.Bytes) != size(file) ||
		inspection.RemainingBytes != 32<<20-int(size(file)) || inspection.RemainingCoins != 262141 ||
		inspection.Live != base.Live() || inspection.Live == fullTip.Live() ||
		inspection.Fees != base.Counters().Fees || inspection.Burned != base.Totals().Burned ||
		inspection.Gross != base.Totals().Gross || inspection.Rewards != base.Totals().Rewards {
		t.Fatal("inspection disagrees with the historical execution", inspection)
	}
	t.Logf("inspection=%v remaining_bytes=%d", time.Since(started), inspection.RemainingBytes)
	started = time.Now()
	must(t, qledger.RestoreSnapshot(path("restored.db"), genesis, file, pin))
	open := func() *qledger.Application {
		a, err := qledger.OpenSnapshotApplication(path("restored.db"), genesis, pin)
		must(t, err)
		return a
	}
	a := open()
	defer a.Close()
	restoredBase, restoredRoot := a.Store().Tip()
	if restoredBase.Height() != h || restoredRoot != baseRoot || restoredBase.Live() != inspection.Live ||
		restoredBase.Counters() != base.Counters() || restoredBase.Totals() != base.Totals() {
		t.Fatal("restored checkpoint disagrees with inspected execution")
	}
	got, err := a.Store().Balances()
	must(t, err)
	if !maps.Equal(got, balances) || !proto.Equal(finalize(a, prev), want) {
		t.Fatal("snapshot balances or successor execution differ")
	}
	must(t, a.Close())
	a = open()
	defer a.Close()
	tip, root := a.Store().Tip()
	got, err = a.Store().Balances()
	must(t, err)
	balances[coin.Owner] = coin.Value
	if root != fullRoot || tip.Height() != h+1 || tip.Totals() != fullTip.Totals() || tip.Counters() != fullTip.Counters() || !maps.Equal(got, balances) {
		t.Fatal("reopened suffix differs from the full journal")
	}
	t.Logf("replay_height=%d app_hash=%x restore_and_reopen=%v", tip.Height(), root, time.Since(started))
	t.Logf("full_db_bytes=%d restored_db_bytes=%d", size(path("full.db")), size(path("restored.db")))
	started = time.Now()
	again, err := a.ExportSnapshot(path("again.snap"), successor)
	must(t, err)
	must(t, a.Close())
	raw, err := os.ReadFile(file)
	must(t, err)
	other, err := os.ReadFile(path("again.snap"))
	must(t, err)
	if !bytes.HasPrefix(raw, []byte(fmt.Sprintf("QNR2/SNAPSHOT/%d\x00", version))) || sha256.Sum256(raw) != pin || pin != again || !bytes.Equal(raw, other) {
		t.Fatal("unexpected snapshot version, digest or re-export bytes")
	}
	t.Logf("reexport=%v", time.Since(started))
	src := snapshotSource{path: file, pin: fmt.Sprintf("%x", pin)}
	owner := fmt.Sprintf("%x", baseCoin.Owner)
	for _, first := range []bool{true, false} {
		started = time.Now()
		w, err := openWallet(observer, path("manifest"), fmt.Sprintf("%x", sha256.Sum256(manifest)), path("wallet"), first, src)
		must(t, err)
		res, err := w.execute(t.Context(), request{Method: "discover", Owner: owner, MinHeight: fmt.Sprint(h)})
		lockedOwner := fmt.Sprintf("%x", initial.Validators()[1].Owner)
		otherRes, otherErr := w.execute(t.Context(), request{Method: "discover", Owner: lockedOwner, MinHeight: fmt.Sprint(h)})
		must(t, w.Close())
		must(t, err)
		must(t, otherErr)
		page := res.(ownerPage)
		locked := otherRes.(ownerPage)
		if locked.checkpoint != page.checkpoint || !locked.Historical || locked.SnapshotSHA256 != inspection.SHA ||
			locked.Owner != lockedOwner || locked.TotalAtoms != "1" || locked.TotalOutputs != 1 ||
			len(locked.Coins) != 1 || locked.NextCursor != "" || locked.TotalOutputs+page.TotalOutputs != inspection.LiveCoins {
			t.Fatal("wallet and inspected snapshot disagree on the second owner")
		}
		firstAmount, err := utxo.ParseAmount(page.TotalAtoms)
		must(t, err)
		otherAmount, err := utxo.ParseAmount(locked.TotalAtoms)
		must(t, err)
		live, err := firstAmount.Add(otherAmount)
		must(t, err)
		if live != inspection.Live || page.AppHash != inspection.Root || page.ResultsHash != inspection.Results {
			t.Fatal("wallet amounts or execution commitments disagree with inspection")
		}
		if !page.Historical || page.checkpoint != checkpointOf(successor) || page.SnapshotSHA256 != src.pin || page.Owner != owner ||
			page.TotalOutputs != 1 || len(page.Coins) != 1 || page.NextCursor != "" || page.TotalAtoms != baseCoin.Value.String() ||
			page.TotalQBTC != baseCoin.Value.QBTCString() || page.Coins[0].Point != fmt.Sprintf("%x:0", basePoint.TxID) ||
			page.Coins[0].First != fmt.Sprint(h) || page.Coins[0].Atoms != page.TotalAtoms {
			t.Fatal("wrong historical wallet output", page)
		}
		t.Logf("wallet_init=%v atoms=%s load_and_discover=%v", first, page.TotalAtoms, time.Since(started))
	}
}
