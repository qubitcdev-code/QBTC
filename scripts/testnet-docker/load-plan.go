package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

const transfersPerLane = 150

func text(h utxo.Hash) string { return hex.EncodeToString(h[:]) }

type plannedTransfer struct {
	Raw       []byte      `json:"raw"`
	Hash      string      `json:"hash"`
	ID        string      `json:"id"`
	Payer     string      `json:"payer"`
	Recipient string      `json:"recipient"`
	Amount    utxo.Amount `json:"amount"`
	Fee       utxo.Amount `json:"fee"`
}

type recordedOutput struct {
	ID     string      `json:"tx_id"`
	Index  uint32      `json:"index"`
	Owner  string      `json:"owner_id"`
	Amount utxo.Amount `json:"amount"`
}

func hash(s string) (utxo.Hash, error) {
	var result utxo.Hash
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != len(result) {
		return result, fmt.Errorf("invalid identifier %q", s)
	}
	copy(result[:], raw)
	return result, nil
}

func (r recordedOutput) input() (utxo.Outpoint, utxo.Output, error) {
	id, err := hash(r.ID)
	if err != nil {
		return utxo.Outpoint{}, utxo.Output{}, err
	}
	owner, err := hash(r.Owner)
	return utxo.Outpoint{TxID: id, Index: r.Index}, utxo.Output{
		Amount: r.Amount, ConditionType: utxo.ConditionMLDSA65, OwnerID: owner,
	}, err
}

func readJSON(path string, destination any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, destination)
}

func walletFor(path string, owner utxo.Hash) (*mldsa65.PrivateKey, utxo.Witness, error) {
	var witness utxo.Witness
	wallet, err := os.ReadFile(path)
	if err != nil {
		return nil, witness, err
	}
	seed, valid := bytes.CutPrefix(wallet, []byte("QBTC-TEST-WALLET-v1\x00"))
	if !valid || len(seed) != mldsa65.SeedSize {
		return nil, witness, fmt.Errorf("invalid disposable wallet format")
	}
	public, private := mldsa65.NewKeyFromSeed((*[mldsa65.SeedSize]byte)(seed))
	public.Pack(&witness.PublicKey)
	if utxo.OwnerID(witness.PublicKey) != owner {
		return nil, witness, fmt.Errorf("wallet does not own its allocation")
	}
	return private, witness, nil
}

func sign(body utxo.Body, previous utxo.Output, key *mldsa65.PrivateKey, witness utxo.Witness) (plannedTransfer, error) {
	msg, err := utxo.SpendMessage(body, 0, previous)
	if err != nil {
		return plannedTransfer{}, err
	}
	if err := mldsa65.SignTo(key, msg, []byte(utxo.SpendContext), false, witness.Signature[:]); err != nil {
		return plannedTransfer{}, err
	}
	raw, err := utxo.EncodeTransaction(utxo.Transaction{Body: body, Witnesses: []utxo.Witness{witness}})
	if err != nil {
		return plannedTransfer{}, err
	}
	id, transport, err := utxo.TransactionIDs(raw)
	return plannedTransfer{Raw: raw, ID: text(id), Hash: text(transport)}, err
}

func fund(network utxo.Hash, inputPath, wallet, ownersPath string) error {
	var record recordedOutput
	if err := readJSON(inputPath, &record); err != nil {
		return err
	}
	outpoint, previous, err := record.input()
	if err != nil {
		return err
	}
	var owners []string
	if err := readJSON(ownersPath, &owners); err != nil {
		return err
	}
	if len(owners) != 8 {
		return fmt.Errorf("expected eight load wallet owners")
	}
	outputs := make([]utxo.Output, 0, len(owners)+1)
	allocation := utxo.AmountFromUint64(9_000_000_000_000_000_000)
	remaining := previous
	for _, label := range owners {
		owner, err := hash(label)
		if err != nil {
			return err
		}
		remaining.Amount, err = remaining.Amount.Sub(allocation)
		if err != nil {
			return err
		}
		outputs = append(outputs, utxo.Output{Amount: allocation, ConditionType: utxo.ConditionMLDSA65, OwnerID: owner})
	}
	if remaining.Amount.IsZero() {
		return fmt.Errorf("funding must leave change")
	}
	outputs = append(outputs, remaining)
	key, witness, err := walletFor(wallet, previous.OwnerID)
	if err != nil {
		return err
	}
	tx, err := sign(utxo.Body{NetworkID: network, Inputs: []utxo.Outpoint{outpoint}, Outputs: outputs}, previous, key, witness)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(tx)
}

func plan(network utxo.Hash, inputPath, walletDir string, recipients [2]utxo.Hash) error {
	var inputs []recordedOutput
	if err := readJSON(inputPath, &inputs); err != nil {
		return err
	}
	results := make([][]plannedTransfer, len(inputs))
	for lane, input := range inputs {
		outpoint, original, err := input.input()
		if err != nil {
			return err
		}
		payer := text(original.OwnerID)
		private, witness, err := walletFor(filepath.Join(walletDir, payer+".key"), original.OwnerID)
		if err != nil {
			return err
		}
		remaining := original
		for index := range transfersPerLane {
			// Preserve the previous workload's values in QBTC at the new scale.
			const scale = uint64(10_000_000_000)
			amount := utxo.AmountFromUint64(uint64(1_000_000*(1+(lane+index)%9)) * scale)
			fee := utxo.AmountFromUint64(uint64(25_000*((lane+index)%4)) * scale)
			recipient := recipients[(lane+index)%len(recipients)]
			cost, err := amount.Add(fee)
			if err != nil {
				return err
			}
			change := remaining
			change.Amount, err = remaining.Amount.Sub(cost)
			if err != nil || change.Amount.IsZero() {
				return fmt.Errorf("planned transfer exceeds funds")
			}
			body := utxo.Body{NetworkID: network, Inputs: []utxo.Outpoint{outpoint}, Outputs: []utxo.Output{
				{Amount: amount, ConditionType: utxo.ConditionMLDSA65, OwnerID: recipient}, change,
			}}
			tx, err := sign(body, remaining, private, witness)
			if err != nil {
				return err
			}
			id, err := hash(tx.ID)
			if err != nil {
				return err
			}
			tx.Payer, tx.Recipient, tx.Amount, tx.Fee = payer, text(recipient), amount, fee
			results[lane] = append(results[lane], tx)
			outpoint = utxo.Outpoint{TxID: id, Index: 1}
			remaining = change
		}
	}
	return json.NewEncoder(os.Stdout).Encode(results)
}

func execute(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("expected fund or plan and a network manifest")
	}
	raw, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}
	manifest, err := genesis.Parse(raw)
	if err != nil {
		return err
	}
	network := manifest.LedgerGenesis().NetworkID
	switch {
	case args[0] == "fund" && len(args) == 5:
		return fund(network, args[2], args[3], args[4])
	case args[0] == "plan" && len(args) == 6:
		var recipients [2]utxo.Hash
		for i, arg := range args[4:] {
			recipients[i], err = hash(arg)
			if err != nil {
				return err
			}
		}
		return plan(network, args[2], args[3], recipients)
	default:
		return fmt.Errorf("invalid funding or planning arguments")
	}
}

func main() {
	if err := execute(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
