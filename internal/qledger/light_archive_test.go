//go:build devnet_integration

package qledger

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/finality"
)

// The archive is a test fixture for the full node. Light sees only
// signed headers and the corresponding individual proofs.
func TestLightSustainedArchive(t *testing.T) {
	dir, pin := os.Getenv("QBTC_LIGHT_ARCHIVE"), os.Getenv("QBTC_LIGHT_PIN")
	if dir == "" && pin == "" {
		t.Skip("provide the sustained archive and its independent manifest digest")
	}
	if !filepath.IsAbs(dir) || len(pin) != 64 {
		t.Fatal("expected an absolute archive directory and a manifest digest")
	}
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, name))
		appMust(t, err)
		return raw
	}
	manifest := read("manifest.bin")
	if fmt.Sprintf("%x", sha256.Sum256(manifest)) != pin {
		t.Fatal("wrong manifest digest")
	}
	light, err := NewLight(manifest)
	appMust(t, err)
	doc, err := EngineGenesis(manifest)
	appMust(t, err)
	chain, err := proofChain(doc)
	appMust(t, err)
	raw, err := cmtjson.MarshalIndent(doc, "", "  ")
	appMust(t, err)
	path := filepath.Join(t.TempDir(), "ledger.db")
	app, err := OpenApplication(path, raw)
	appMust(t, err)
	defer func() {
		if app != nil {
			app.Close()
		}
	}()
	ctx := context.Background()
	params := doc.ConsensusParams.ToProto()
	_, err = app.InitChain(ctx, &abci.RequestInitChain{
		ChainId: doc.ChainID, Time: doc.GenesisTime, InitialHeight: doc.InitialHeight,
		AppStateBytes: doc.AppState, Validators: types.TM2PB.ValidatorUpdates(chain.Validators), ConsensusParams: &params,
	})
	appMust(t, err)
	initial := app.GenesisRoot()
	root, results := initial[:], sm.TxResultsHash(nil)
	type decision struct {
		Block  *types.Block
		Commit *types.Commit
	}
	var prev decision
	var previousResults []*abci.ExecTxResult
	var points []utxo.Outpoint
	unspent := make(map[utxo.Outpoint]Coin)
	var successor *types.SignedHeader
	process := func(data []byte, last bool) {
		t.Helper()
		var next decision
		appMust(t, cmtjson.Unmarshal(data, &next))
		b := next.Block
		_, err := VerifyBlock(doc, prev.Block, b, next.Commit)
		appMust(t, err)
		if !bytes.Equal(root, b.AppHash) || !bytes.Equal(results, b.LastResultsHash) {
			t.Fatalf("execution mismatch before height %d", b.Height)
		}
		successor = &types.SignedHeader{Header: &b.Header, Commit: next.Commit}
		if prev.Block != nil {
			current := &types.SignedHeader{Header: &prev.Block.Header, Commit: prev.Commit}
			for i, tx := range prev.Block.Txs {
				result := &ctypes.ResultTx{
					Hash: tx.Hash(), Height: prev.Block.Height, Index: uint32(i),
					Tx: tx, Proof: prev.Block.Txs.Proof(i), TxResult: *previousResults[i],
				}
				appMust(t, light.VerifyReceipt(utxo.Hash(tx.Hash()), result, current, successor))
				point, input, coin := archiveTransfer(t, tx, prev.Block.Height)
				delete(unspent, input)
				unspent[point] = coin
				points = append(points, point)
			}
		}
		if last {
			if len(b.Txs) != 0 {
				t.Fatal("expected an empty terminal successor")
			}
			return
		}
		out, err := app.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{
			Hash: b.Hash(), Height: b.Height, Time: b.Time, Txs: b.Txs.ToSliceOfBytes(),
			NextValidatorsHash: b.NextValidatorsHash, ProposerAddress: b.ProposerAddress,
			Misbehavior:       b.Evidence.Evidence.ToABCI(),
			DecidedLastCommit: sm.BuildLastCommitInfo(b, chain.Validators, doc.InitialHeight),
		})
		appMust(t, err)
		// Check every field, including metadata omitted by TxResultsHash.
		// This also enforces the count and rejects nil results.
		results, err = finality.ResultCommitment(len(b.Txs), out.TxResults)
		appMust(t, err)
		previousResults = out.TxResults
		_, err = app.Commit(ctx, &abci.RequestCommit{})
		appMust(t, err)
		root = out.AppHash
		prev = next
	}
	f, err := os.Open(filepath.Join(dir, "blocks.jsonl"))
	appMust(t, err)
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 128<<10), 16<<20)
	for sc.Scan() {
		process(sc.Bytes(), false)
	}
	appMust(t, sc.Err())
	process(read("node0.json"), true)
	if len(points) != 33000 || len(unspent) != 1024 {
		t.Fatalf("unexpected sustained profile: %d transfers and %d live outputs", len(points), len(unspent))
	}
	appMust(t, app.Close())
	app, err = OpenApplication(path, raw)
	appMust(t, err)
	present := 0
	for i := 0; i < len(points); i += MaxQueryPoints {
		batch := points[i:min(i+MaxQueryPoints, len(points))]
		key, err := EncodePoints(batch)
		appMust(t, err)
		res, err := app.Query(ctx, &abci.RequestQuery{Path: UTXOPath, Height: successor.Height - 1, Data: key, Prove: true})
		appMust(t, err)
		coins, err := light.VerifyCoins(batch, res, successor)
		appMust(t, err)
		for j, p := range batch {
			c, ok := unspent[p]
			if ok != (coins[j] != nil) || (ok && c != *coins[j]) {
				t.Fatalf("incorrect proof for output %d", i+j)
			}
			if ok {
				present++
			}
		}
	}
	if present != len(unspent) {
		t.Fatal("inconsistent live output count")
	}
	t.Logf("execution height %d, root %x, receipts %d, present %d, absent %d", successor.Height-1, root, len(points), present, len(points)-present)
}

func archiveTransfer(t *testing.T, raw []byte, h int64) (utxo.Outpoint, utxo.Outpoint, Coin) {
	t.Helper()
	const witness = mldsa65.PublicKeySize + mldsa65.SignatureSize
	if !bytes.HasPrefix(raw, []byte(magic)) || len(raw) <= witness {
		t.Fatal("expected a transfer")
	}
	tx, err := utxo.DecodeTransaction(raw[len(magic):])
	appMust(t, err)
	if len(tx.Inputs) != 1 || len(tx.Outputs) != 1 {
		t.Fatal("expected one input and one output")
	}
	out := tx.Outputs[0]
	id := digest("tx", raw[:len(raw)-witness])
	return utxo.Outpoint{TxID: id}, tx.Inputs[0], Coin{Value: out.Amount, Owner: out.OwnerID, First: h}
}
