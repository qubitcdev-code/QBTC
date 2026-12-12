package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/devnet"
)

//go:embed explorer.html
var explorerPage []byte

const (
	maxExplorerHeight  = 10000
	maxExplorerEntries = 100000
)

type explorerTransaction struct {
	ID          string          `json:"transaction_id"`
	Hash        string          `json:"transaction_hash"`
	Inputs      []receiptOutput `json:"inputs"`
	Outputs     []receiptOutput `json:"outputs"`
	InputTotal  string          `json:"input_total_qbtc"`
	OutputTotal string          `json:"output_total_qbtc"`
	Fee         string          `json:"fee_qbtc"`
	Atomic      string          `json:"fee_atomic"`
}

type explorerBlock struct {
	Height       int64                 `json:"height"`
	Hash         string                `json:"block_hash"`
	App          string                `json:"app_hash"`
	Results      string                `json:"results_hash"`
	Transactions []explorerTransaction `json:"transactions"`
}

type explorerHistory struct {
	Chain    string            `json:"chain_id"`
	Height   uint64            `json:"execution_height"`
	Fees     string            `json:"burned_fees_qbtc"`
	Genesis  []receiptOutput   `json:"genesis"`
	Blocks   []explorerBlock   `json:"blocks"`
	Balances map[string]string `json:"balances"`

	unspent map[utxo.Outpoint]utxo.Output
	burned  utxo.Amount
	entries int
}

func newExplorer(chain string, g utxo.Genesis) *explorerHistory {
	h := &explorerHistory{Chain: chain, unspent: make(map[utxo.Outpoint]utxo.Output), Balances: make(map[string]string), entries: len(g.Allocations)}
	id := utxo.GenesisTxID(g.NetworkID)
	for i, out := range g.Allocations {
		p := utxo.Outpoint{TxID: id, Index: uint32(i)}
		h.Genesis = append(h.Genesis, h.credit(p, out))
	}
	return h
}

func (h *explorerHistory) credit(p utxo.Outpoint, out utxo.Output) receiptOutput {
	entry := receiptEntry(p, out)
	h.unspent[p] = out
	// Keep owners in the index after their last output has been spent.
	h.Balances[entry.Owner] = "0"
	return entry
}

func (h *explorerHistory) visit(b devnet.VerifiedBlock) error {
	block := explorerBlock{Height: b.Height, Hash: hex.EncodeToString(b.Hash[:]), App: hex.EncodeToString(b.AppHash[:]),
		Results: hex.EncodeToString(b.ResultsHash), Transactions: make([]explorerTransaction, 0, len(b.Transactions))}
	for _, raw := range b.Transactions {
		id, hash, err := utxo.TransactionIDs(raw)
		if err != nil {
			return err
		}
		tx, err := utxo.DecodeTransaction(raw)
		if err != nil {
			return err
		}
		h.entries += len(tx.Inputs) + len(tx.Outputs)
		if h.entries > maxExplorerEntries {
			return fmt.Errorf("explorer exceeds %d input and output records", maxExplorerEntries)
		}
		row := explorerTransaction{ID: hex.EncodeToString(id[:]), Hash: hex.EncodeToString(hash[:])}
		var in, out utxo.Amount
		for _, p := range tx.Inputs {
			value, ok := h.unspent[p]
			if !ok {
				return fmt.Errorf("unresolved explorer input %x:%d", p.TxID, p.Index)
			}
			in, err = in.Add(value.Amount)
			if err != nil {
				return err
			}
			row.Inputs = append(row.Inputs, receiptEntry(p, value))
			delete(h.unspent, p)
		}
		for i, value := range tx.Outputs {
			out, err = out.Add(value.Amount)
			if err != nil {
				return err
			}
			row.Outputs = append(row.Outputs, h.credit(utxo.Outpoint{TxID: id, Index: uint32(i)}, value))
		}
		fee, err := in.Sub(out)
		if err != nil {
			return err
		}
		h.burned, err = h.burned.Add(fee)
		if err != nil {
			return err
		}
		row.InputTotal, row.OutputTotal = in.QBTCString(), out.QBTCString()
		row.Fee, row.Atomic = fee.QBTCString(), fee.String()
		block.Transactions = append(block.Transactions, row)
	}
	h.Blocks = append(h.Blocks, block)
	return nil
}

func (h *explorerHistory) reconcile(state utxo.Snapshot) error {
	if uint64(len(h.Blocks)) != state.Height || h.burned != state.BurnedFees || !maps.Equal(h.unspent, state.UTXOs) {
		return errors.New("explorer history disagrees with verified ledger")
	}
	h.Height, h.Fees = state.Height, state.BurnedFees.QBTCString()
	totals := make(map[utxo.Hash]utxo.Amount)
	for _, out := range state.UTXOs {
		total, err := totals[out.OwnerID].Add(out.Amount)
		if err != nil {
			return err
		}
		totals[out.OwnerID] = total
	}
	for owner, total := range totals {
		h.Balances[hex.EncodeToString(owner[:])] = total.QBTCString()
	}
	return nil
}

func exportExplorer(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("explorer", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	manifestPath := flags.String("manifest", "", "trusted QBTC genesis manifest")
	endpoint := flags.String("rpc", defaultRPC, "CometBFT RPC endpoint")
	height := flags.Int64("height", 0, "last execution height")
	path := flags.String("out", "", "new offline HTML file")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := io.WriteString(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if *manifestPath == "" || *height < 1 || *height > maxExplorerHeight || *path == "" || flags.NArg() != 0 {
		return fmt.Errorf("explorer requires --manifest PATH, --height 1..%d and --out FILE", maxExplorerHeight)
	}
	if _, err := os.Lstat(*path); err == nil {
		return errors.New("explorer output already exists")
	} else if !os.IsNotExist(err) {
		return err
	}
	manifest, client, err := verificationSource(*manifestPath, *endpoint)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "qbtc-explorer-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	history := newExplorer(manifest.ChainID(), manifest.LedgerGenesis())
	report, err := devnet.ReplayBlocks(ctx, client, manifest, filepath.Join(dir, "ledger.db"), *height, history.visit)
	if err != nil {
		return err
	}
	if err := history.reconcile(report.State); err != nil {
		return err
	}
	return history.publish(*path)
}

func (h *explorerHistory) publish(path string) error {
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	// Marshal escapes HTML delimiters inside the application/json script.
	prefix, suffix, ok := bytes.Cut(explorerPage, []byte("__QBTC_DATA__"))
	if !ok {
		return errors.New("missing explorer data marker")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".qbtc-explorer-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	for _, part := range [][]byte{prefix, data, suffix} {
		if _, err := f.Write(part); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	// Link only the complete file, without racing to overwrite a user file.
	return os.Link(f.Name(), path)
}
