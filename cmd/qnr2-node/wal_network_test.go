//go:build devnet_integration

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/consensus"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

// Split a stopped observer's short real WAL at record boundaries so the
// integration test can exercise cleanup without a large workload. Keep the
// entire byte stream, including the latest marker, in its original order.
func sealObserverWAL(t *testing.T, head string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(head)
	if err != nil {
		t.Fatal(err)
	}
	reader := bytes.NewReader(raw)
	dec := consensus.NewWALDecoder(reader)
	var segments [][]byte
	for _, suffix := range []string{".000", ".001"} {
		from := len(raw) - reader.Len()
		if _, err := dec.Decode(); err != nil {
			t.Fatal(err)
		}
		segment := raw[from : len(raw)-reader.Len()]
		if err := writeNew(head+suffix, segment); err != nil {
			t.Fatal(err)
		}
		segments = append(segments, segment)
	}
	if reader.Len() == 0 {
		t.Fatal("missing recovery suffix")
	}
	if err := os.WriteFile(head, raw[len(raw)-reader.Len():], 0600); err != nil {
		t.Fatal(err)
	}
	return segments
}

func exerciseObserverWAL(t *testing.T, ctx context.Context, root string, manifest []byte, c *rpc.HTTP,
	start func(int, ...string), stop func(int), wait func(int64) int64) int64 {
	t.Helper()
	genesis, err := qledger.New(manifest)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := os.ReadFile(filepath.Join(root, "coordinator", "slot0.seed"))
	if err != nil || len(seed) != mldsa65.SeedSize {
		t.Fatal("missing test wallet", err)
	}
	_, key := mldsa65.NewKeyFromSeed((*[mldsa65.SeedSize]byte)(seed))
	net := genesis.NetworkID()
	point := utxo.Outpoint{TxID: sha256.Sum256(append(append([]byte("QBTC/QNR2/grant\x00"), net[:]...), 0, 0, 0, 0))}
	coin := qledger.Coin{Owner: genesis.Validators()[0].Owner, Value: genesis.Live(), First: 1}
	tx, err := qledger.SignOne(key, net, point, coin, genesis.Validators()[1].Owner, utxo.AmountFromUint64(8))
	if err != nil {
		t.Fatal(err)
	}
	result, err := c.BroadcastTxCommit(ctx, tx)
	txHash := sha256.Sum256(tx)
	if err != nil || result == nil || result.CheckTx.Code != 0 || result.TxResult.Code != 0 ||
		result.Height <= 0 || !bytes.Equal(result.Hash, txHash[:]) {
		t.Fatal("failed transfer before observer restart", err)
	}
	h := wait(result.Height + 2)
	first := int64(1)
	original, err := c.Block(ctx, &first)
	if err != nil || original == nil || original.Block == nil || original.Block.Height != first {
		t.Fatal("observer missing block one before restart", err)
	}
	head := filepath.Join(root, "node4", "data", "cs.wal", "wal")
	stop(validators)
	segments := sealObserverWAL(t, head)
	check := func(name string, expected []byte) {
		t.Helper()
		if got, err := os.ReadFile(head + name); err != nil || !bytes.Equal(got, expected) {
			t.Fatalf("observer WAL segment %s changed: %v", name, err)
		}
	}
	start(validators)
	h = wait(h + 2)
	// A block-sync replay can advance the tip without adding WAL markers.
	// Wait for the recovered observer to participate in live consensus.
	h = wait(h + 2)
	stop(validators)
	check(".000", segments[0])
	check(".001", segments[1])

	start(validators, "--trim-observer-wal")
	h = wait(h + 2)
	if _, err := os.Lstat(head + ".000"); !os.IsNotExist(err) {
		t.Fatalf("observer did not reclaim the old prefix: %v", err)
	}
	check(".001", segments[1])
	block, err := c.Block(ctx, &first)
	if err != nil || block == nil || block.Block == nil || block.Block.Height != first ||
		!bytes.Equal(block.Block.Hash(), original.Block.Hash()) {
		t.Fatal("observer lost block one", err)
	}
	indexed, err := c.Tx(ctx, txHash[:], false)
	if err != nil || indexed == nil || indexed.Height != result.Height || !bytes.Equal(indexed.Tx, tx) || indexed.TxResult.Code != 0 {
		t.Fatal("observer lost the indexed transfer", err)
	}
	return h
}
