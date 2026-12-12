package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/devnet"
)

func TestWriteReceiptChainedSpend(t *testing.T) {
	public, private := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	var packed [mldsa65.PublicKeySize]byte
	public.Pack(&packed)
	owner, recipient := utxo.OwnerID(packed), utxo.Hash{0xab}
	coins := func(n uint64) utxo.Amount { return utxo.AmountFromUint64(n * utxo.AtomicUnitsPerQBTC) }
	owned := func(n uint64) utxo.Output {
		return utxo.Output{OwnerID: owner, ConditionType: utxo.ConditionMLDSA65, Amount: coins(n)}
	}
	genesis := utxo.Genesis{NetworkID: utxo.Hash{1}, Allocations: []utxo.Output{owned(10), owned(5)}}
	ledger, err := utxo.Open(filepath.Join(t.TempDir(), "ledger.db"), genesis)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	if _, err := ledger.InitChain(genesis); err != nil {
		t.Fatal(err)
	}
	before, err := ledger.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	genesisID := utxo.GenesisTxID(genesis.NetworkID)
	initial := utxo.Outpoint{TxID: genesisID, Index: 0}
	reserve := utxo.Outpoint{TxID: genesisID, Index: 1}
	parent, err := signTransfer(before, public, private, []utxo.Outpoint{initial}, recipient, coins(2), coins(1))
	if err != nil {
		t.Fatal(err)
	}
	parentID, parentHash, err := utxo.TransactionIDs(parent)
	if err != nil {
		t.Fatal(err)
	}

	// Spend the parent's change together with a pre-block output in the same block.
	change := utxo.Outpoint{TxID: parentID, Index: 1}
	intermediate := utxo.Snapshot{State: before.State, UTXOs: map[utxo.Outpoint]utxo.Output{change: owned(7), reserve: owned(5)}}
	child, err := signTransfer(intermediate, public, private, []utxo.Outpoint{change, reserve}, recipient, coins(8), utxo.AmountFromUint64(1))
	if err != nil {
		t.Fatal(err)
	}
	childID, childHash, err := utxo.TransactionIDs(child)
	if err != nil {
		t.Fatal(err)
	}
	block := utxo.Block{Height: 1, Hash: utxo.Hash{0xcd}, Transactions: [][]byte{parent, child}}
	if _, err := ledger.CommitBlock(block); err != nil {
		t.Fatal(err)
	}
	after, err := ledger.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	report := devnet.ReplayReport{State: after, ResultsHash: bytes.Repeat([]byte{0xee}, 32), Transactions: types.Txs{parent, child}, PreviousOutputs: before.UTXOs}

	t.Run("explorer", func(t *testing.T) {
		h := newExplorer("qbtc-test", genesis)
		b := devnet.VerifiedBlock{Height: 1, Hash: block.Hash, AppHash: after.AppHash, ResultsHash: report.ResultsHash, Transactions: report.Transactions}
		if err := h.visit(b); err != nil {
			t.Fatal(err)
		}
		if err := h.reconcile(after); err != nil {
			t.Fatal(err)
		}
		txs := h.Blocks[0].Transactions
		if len(txs) != 2 || txs[0].Outputs[1] != txs[1].Inputs[0] || txs[1].Atomic != "1" ||
			h.Balances[fmt.Sprintf("%x", recipient)] != "10" || h.Balances[fmt.Sprintf("%x", owner)] != "3.999999999999999999" {
			t.Fatalf("incorrect chained spend: %+v", h)
		}
		h = newExplorer("qbtc-test", genesis)
		h.entries = maxExplorerEntries - len(txs[0].Inputs) - len(txs[0].Outputs) - len(txs[1].Inputs) - len(txs[1].Outputs)
		if err := h.visit(b); err != nil || h.entries != maxExplorerEntries {
			t.Fatalf("inclusive record limit failed: %v", err)
		}
		if err := h.visit(b); err == nil || !strings.Contains(err.Error(), "records") {
			t.Fatalf("missing record limit: %v", err)
		}
	})

	type row struct {
		TxID   string  `json:"tx_id"`
		Index  *uint32 `json:"index"`
		Owner  string  `json:"owner_id"`
		Atomic string  `json:"amount_atomic"`
		QBTC   string  `json:"amount_qbtc"`
	}
	hexID := func(id utxo.Hash) string { return fmt.Sprintf("%x", id) }
	entry := func(id utxo.Hash, index uint32, to utxo.Hash, atomic, qbtc string) row {
		return row{hexID(id), &index, hexID(to), atomic, qbtc}
	}
	for _, tc := range []struct {
		name                                   string
		id, hash                               utxo.Hash
		inputs, outputs                        []row
		in, inQBTC, out, outQBTC, fee, feeQBTC string
	}{
		{"parent", parentID, parentHash,
			[]row{entry(genesisID, 0, owner, "10000000000000000000", "10")},
			[]row{entry(parentID, 0, recipient, "2000000000000000000", "2"), entry(parentID, 1, owner, "7000000000000000000", "7")},
			"10000000000000000000", "10", "9000000000000000000", "9", "1000000000000000000", "1"},
		{"child", childID, childHash,
			[]row{entry(parentID, 1, owner, "7000000000000000000", "7"), entry(genesisID, 1, owner, "5000000000000000000", "5")},
			[]row{entry(childID, 0, recipient, "8000000000000000000", "8"), entry(childID, 1, owner, "3999999999999999999", "3.999999999999999999")},
			"12000000000000000000", "12", "11999999999999999999", "11.999999999999999999", "1", "0.000000000000000001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := writeReceipt(&out, "qbtc-test", report, tc.hash); err != nil {
				t.Fatal(err)
			}
			var got struct {
				Chain   string `json:"chain_id"`
				Height  uint64 `json:"execution_height"`
				Block   string `json:"block_hash"`
				App     string `json:"app_hash"`
				Results string `json:"results_hash"`
				ID      string `json:"transaction_id"`
				Hash    string `json:"transaction_hash"`
				Burned  string `json:"burned_fees"`
				Inputs  []row  `json:"inputs"`
				Outputs []row  `json:"outputs"`
				In      string `json:"input_total_atomic"`
				InQBTC  string `json:"input_total_qbtc"`
				Out     string `json:"output_total_atomic"`
				OutQBTC string `json:"output_total_qbtc"`
				Fee     string `json:"fee_atomic"`
				FeeQBTC string `json:"fee_qbtc"`
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			equal := func(a, b row) bool {
				return a.Index != nil && *a.Index == *b.Index && a.TxID == b.TxID && a.Owner == b.Owner && a.Atomic == b.Atomic && a.QBTC == b.QBTC
			}
			if got.Chain != "qbtc-test" || got.Height != block.Height || got.Block != hexID(block.Hash) || got.App != hexID(after.AppHash) ||
				got.Results != fmt.Sprintf("%x", report.ResultsHash) || got.ID != hexID(tc.id) || got.Hash != hexID(tc.hash) ||
				got.Burned != "1000000000000000001" || got.Fee != tc.fee || got.FeeQBTC != tc.feeQBTC ||
				got.In != tc.in || got.InQBTC != tc.inQBTC || got.Out != tc.out || got.OutQBTC != tc.outQBTC ||
				!slices.EqualFunc(got.Inputs, tc.inputs, equal) || !slices.EqualFunc(got.Outputs, tc.outputs, equal) {
				t.Fatalf("unexpected receipt %s", out.String())
			}
		})
	}

	missing := report
	missing.PreviousOutputs = maps.Clone(before.UTXOs)
	delete(missing.PreviousOutputs, reserve)
	for _, tc := range []struct {
		name   string
		report devnet.ReplayReport
		wanted utxo.Hash
	}{
		{"unresolved input", missing, childHash},
		{"unknown transaction", report, utxo.Hash{0xff}},
		{"body ID instead of transport hash", report, childID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := writeReceipt(&out, "qbtc-test", tc.report, tc.wanted); err == nil || out.Len() != 0 {
				t.Fatalf("expected error and empty output, got %q and %v", out.String(), err)
			}
		})
	}
}

func TestReceiptInvalidArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid arguments reached RPC")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	hash := strings.Repeat("ab", 32)
	base := []string{"receipt", "--rpc", server.URL, "--manifest", filepath.Join("..", "..", "genesis", "testdata", "devnet-v2.json")}
	for _, args := range [][]string{
		{"--height", "1"},
		{"--tx-hash", "xy"},
		{"--tx-hash", hash, "--owner-id", hash},
		{"--tx-hash", hash, "--height", "-1"},
		{"--tx-hash", hash, "--height", "9223372036854775807"},
		{"--tx-hash", hash, "extra"},
	} {
		var out, stderr bytes.Buffer
		if err := run(t.Context(), append(slices.Clone(base), args...), nil, &out, &stderr); err == nil || out.Len() != 0 {
			t.Fatalf("unexpected receipt for %v: %q, error %v", args, out.String(), err)
		}
	}
}
