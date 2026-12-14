package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/cometnode"
	"github.com/qubitcdev-code/QBTC/internal/nativelab"
)

type receipt struct {
	Height int64       `json:"height"`
	Hash   string      `json:"tx_hash"`
	Amount utxo.Amount `json:"amount"`
}

func spend(ctx context.Context, client *rpc.HTTP, manifest []byte, report *nativelab.Report, wallet, recipient string, out io.Writer) error {
	to, err := hex.DecodeString(recipient)
	if err != nil || len(to) != 32 || hex.EncodeToString(to) != recipient || wallet == "" {
		return errors.New("spend requires a private wallet and lowercase hex recipient")
	}
	data, err := cometnode.ReadPrivateFile(wallet)
	if err != nil {
		return err
	}
	if len(data) != len(walletPrefix)+mldsa65.SeedSize || !bytes.HasPrefix(data, []byte(walletPrefix)) {
		return errors.New("invalid disposable QNR1 wallet")
	}
	raw, amount, err := report.SpendOne((*[mldsa65.SeedSize]byte)(data[len(walletPrefix):]), utxo.Hash(to))
	if err != nil {
		return err
	}
	wire := types.Tx(raw)
	hash := wire.Hash()
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	ack, err := client.BroadcastTxSync(bounded, wire)
	if err != nil || ack == nil || !bytes.Equal(ack.Hash, hash) {
		return fmt.Errorf("unknown outcome for %x, check history before retrying: %v", hash, err)
	}
	if ack.Code != 0 {
		return fmt.Errorf("transaction %x rejected with code %d", hash, ack.Code)
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		found, err := client.Tx(bounded, hash, false)
		if err == nil && found != nil {
			if found.Height <= report.Height || !bytes.Equal(found.Hash, hash) || !bytes.Equal(found.Tx, wire) {
				return errors.New("unexpected indexed transaction")
			}
			status, err := client.Status(bounded)
			if err == nil && status != nil && status.SyncInfo.LatestBlockHeight > found.Height {
				confirmed, err := nativelab.Replay(bounded, client, manifest, found.Height)
				if err != nil {
					return fmt.Errorf("cannot verify confirmation of %x: %w", hash, err)
				}
				if !confirmed.Includes(found.Index, hash) {
					return errors.New("transaction absent from authenticated block")
				}
				return json.NewEncoder(out).Encode(receipt{found.Height, hex.EncodeToString(hash), amount})
			}
		}
		select {
		case <-bounded.Done():
			return fmt.Errorf("confirmation unknown for %x, check history before retrying: %w", hash, bounded.Err())
		case <-ticker.C:
		}
	}
}
