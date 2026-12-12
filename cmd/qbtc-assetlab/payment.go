package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	core "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/assetlab"
)

type paymentRPC interface {
	assetlab.History
	BroadcastTxSync(context.Context, types.Tx) (*core.ResultBroadcastTx, error)
	Tx(context.Context, []byte, bool) (*core.ResultTx, error)
	Status(context.Context) (*core.ResultStatus, error)
}

type payment struct {
	Status        string      `json:"status"`
	ChainID       string      `json:"chain_id"`
	At            int64       `json:"preview_height"`
	Height        int64       `json:"height,omitempty"`
	ID            string      `json:"id"`
	TransportHash string      `json:"transport_hash"`
	Owner         string      `json:"owner_id"`
	Recipient     string      `json:"recipient"`
	Asset         string      `json:"asset"`
	Quantity      utxo.Amount `json:"quantity"`
	Fee           utxo.Amount `json:"fee"`
	Change        utxo.Amount `json:"native_change"`
	Native        string      `json:"native_input"`
	Tokens        []string    `json:"token_inputs"`
}

func point(p utxo.Outpoint) string { return fmt.Sprintf("%x:%d", p.TxID, p.Index) }

func parseID(text string) (utxo.Hash, error) {
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != 32 || hex.EncodeToString(raw) != text || utxo.Hash(raw) == (utxo.Hash{}) {
		return utxo.Hash{}, errors.New("expected a nonzero 32-byte lowercase hex ID")
	}
	return utxo.Hash(raw), nil
}

func paymentCommand(ctx context.Context, op string, args []string, out io.Writer) error {
	flags := flag.NewFlagSet(op, flag.ContinueOnError)
	lab := flags.Bool("experimental", false, "enable disposable QAL1 payments")
	submit := flags.Bool("submit", false, "broadcast and wait for signed confirmation")
	path := flags.String("genesis", "", "trusted QAL1 genesis")
	var network labNetwork
	network.register(flags)
	endpoint := flags.String("rpc", "", "local HTTP RPC endpoint")
	height := flags.Int64("height", 0, "authenticated input selection height")
	wallet := flags.String("wallet", "", "private lab wallet file")
	quantity := flags.String("quantity", "", "positive indivisible asset units")
	fee := flags.String("fee", "", "positive native fee in atoms")
	var asset, recipient string
	if op == "transfer" {
		flags.StringVar(&asset, "asset", "", "issued asset ID")
		flags.StringVar(&recipient, "recipient", "", "recipient owner ID")
	} else if op != "issue" {
		return errors.New("unsupported QAL1 operation")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !*lab || flags.NArg() != 0 || *height < 1 || *path == "" || *wallet == "" {
		return errors.New("requires --experimental --genesis PATH --rpc URL --wallet PATH --height H --quantity UNITS --fee ATOMS")
	}
	units, err := utxo.ParseAmount(*quantity)
	if err != nil || units.IsZero() {
		return errors.New("invalid quantity")
	}
	cost, err := utxo.ParseAmount(*fee)
	if err != nil || cost.IsZero() {
		return errors.New("invalid fee")
	}
	client, err := network.localRPC(*endpoint)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	m, err := assetlab.ParseEngineGenesis(raw)
	if err != nil {
		return err
	}
	owner, key, err := loadWallet(*wallet)
	if err != nil {
		return err
	}
	request := assetlab.Body{Op: assetlab.Issue, Recipient: owner, Fee: cost, Quantity: units}
	if op == "transfer" {
		request.Op = assetlab.Transfer
		if request.Asset, err = parseID(asset); err != nil {
			return err
		}
		if request.Recipient, err = parseID(recipient); err != nil {
			return err
		}
	}
	report, err := assetlab.Replay(ctx, client, m, *height)
	if err != nil {
		return err
	}
	body, err := report.Plan(owner, request)
	if err != nil {
		return err
	}
	wire, err := assetlab.Sign(body, key)
	if err != nil {
		return err
	}
	tx, err := assetlab.Decode(wire)
	if err != nil {
		return err
	}
	id := tx.Asset
	if tx.Op == assetlab.Issue {
		id = tx.IssuedID
	}
	result := payment{Status: "preview", ChainID: m.ChainID(), At: *height, ID: hex.EncodeToString(tx.ID[:]),
		TransportHash: hex.EncodeToString(types.Tx(wire).Hash()), Owner: hex.EncodeToString(owner[:]),
		Recipient: hex.EncodeToString(tx.Recipient[:]), Asset: hex.EncodeToString(id[:]), Quantity: units, Fee: cost,
		Change: tx.Change, Native: point(tx.Native), Tokens: []string{}}
	for _, input := range tx.Tokens {
		result.Tokens = append(result.Tokens, point(input))
	}
	if *submit {
		bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		if err := broadcast(bounded, client, m, wire, &result); err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(result)
}

func broadcast(ctx context.Context, client paymentRPC, m *assetlab.Manifest, wire types.Tx, p *payment) error {
	got, err := client.BroadcastTxSync(ctx, wire)
	if err != nil || got == nil {
		return fmt.Errorf("submission outcome unknown for %s, check history before retrying: %v", p.TransportHash, err)
	}
	if !bytes.Equal(got.Hash, wire.Hash()) {
		return fmt.Errorf("unverified admission response for %s, check history before retrying", p.TransportHash)
	}
	if got.Code != 0 {
		return fmt.Errorf("admission rejected for %s with code %d", p.TransportHash, got.Code)
	}
	h, err := confirm(ctx, client, m, wire, p)
	if err != nil {
		return fmt.Errorf("admitted %s, confirmation unknown, check history before retrying: %w", p.TransportHash, err)
	}
	p.Status = "confirmed"
	p.Height = h
	return nil
}

// The index and status RPCs only locate a candidate. Replay binds the exact
// transport hash, transaction ID and position to a signed block and successor.
func confirm(ctx context.Context, client paymentRPC, m *assetlab.Manifest, wire types.Tx, p *payment) (int64, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		found, err := client.Tx(ctx, wire.Hash(), false)
		if err == nil && found != nil {
			if found.Height <= p.At || !bytes.Equal(found.Tx, wire) || !bytes.Equal(found.Hash, wire.Hash()) {
				return 0, errors.New("unexpected indexed transaction")
			}
			status, err := client.Status(ctx)
			if err == nil && status != nil && status.SyncInfo.LatestBlockHeight > found.Height {
				report, err := assetlab.Replay(ctx, client, m, found.Height)
				if err != nil {
					return 0, err
				}
				for _, r := range report.Transactions {
					if r.Height == found.Height && r.Index == int(found.Index) && r.ID == p.ID && r.TransportHash == p.TransportHash && r.Fee == p.Fee {
						return r.Height, nil
					}
				}
				return 0, errors.New("transaction absent from authenticated execution")
			}
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-ticker.C:
		}
	}
}
