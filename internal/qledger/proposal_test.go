package qledger

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func TestFairProposal(t *testing.T) {
	// Repeat the first 100-atom grant. Each index produces its own ID.
	const count = 193
	m := ledgerManifest(t)
	grant := bytes.Clone(m[headerSize : headerSize+grantSize])
	m = le.AppendUint32(m[:headerSize-4], count)
	m = append(m, bytes.Repeat(grant, count)...)
	doc, err := EngineGenesis(m)
	appMust(t, err)
	raw, err := cmtjson.Marshal(doc)
	appMust(t, err)
	_, init := appProfile(t)
	init.ChainId, init.AppStateBytes = doc.ChainID, doc.AppState
	fair, err := OpenFairApplication(filepath.Join(t.TempDir(), "fair"), raw)
	appMust(t, err)
	defer fair.Close()
	fifo, err := OpenApplication(filepath.Join(t.TempDir(), "fifo"), raw)
	appMust(t, err)
	defer fifo.Close()
	for _, a := range []*Application{fifo, fair} {
		_, err = a.InitChain(t.Context(), init)
		appMust(t, err)
	}
	s, root := fair.Store().Tip()
	txs := make([][]byte, count)
	outputs := make([]utxo.Outpoint, count)
	var child []byte
	for i := range count {
		p := utxo.Outpoint{TxID: digest("grant", s.network[:], le.AppendUint32(nil, uint32(i)))}
		c, err := fair.Store().Lookup(p)
		appMust(t, err)
		fee := uint64(1)
		switch {
		case i == 192:
			fee = 99
		case i >= 160:
			fee = 32
		case i >= 127:
			fee = 16
		case i >= 64:
			fee = 8
		}
		txs[i], outputs[i] = signLedger(t, s, p, c, fee)
		if i == 0 {
			c.Value = utxo.AmountFromUint64(99)
			child, _ = signLedger(t, s, outputs[i], c, 97)
		}
	}
	budget := 128 * types.ComputeProtoSizeForTxs([]types.Tx{txs[0]})
	check := func(a *Application, candidates [][]byte, limit int64, want [][]byte) {
		t.Helper()
		input := slices.Clone(candidates)
		out, err := a.PrepareProposal(t.Context(), &abci.RequestPrepareProposal{Height: 1, Txs: input, MaxTxBytes: limit})
		appMust(t, err)
		if !slices.EqualFunc(candidates, input, bytes.Equal) || !slices.EqualFunc(out.Txs, want, bytes.Equal) {
			t.Fatalf("unexpected order or mutated request: got %d, want %d", len(out.Txs), len(want))
		}
		other := fifo
		if a == fifo {
			other = fair
		}
		block := ledgerBlock(s, init.Time, out.Txs...)
		res, err := other.ProcessProposal(t.Context(), appProposal(appRequest(other, block)))
		appMust(t, err)
		if !res.IsAccepted() {
			t.Fatal("proposal rejected across policies")
		}
	}
	// Tie at the cutoff excludes index 159. Index 192 exceeds the scan bound.
	want := slices.Concat(txs[:64], txs[160:192], txs[127:159])
	check(fifo, txs, budget, txs[:128])
	check(fair, txs, budget, want)
	check(fair, txs, budget, want)
	check(fair, txs, budget-1, txs[:127])
	check(fair, txs[:128], budget, txs[:128])
	bad := bytes.Clone(txs[192])
	bad[len(bad)-1] ^= 1
	for _, barrier := range [][]byte{bad, txs[0], []byte("QRC2")} {
		check(fair, slices.Insert(slices.Clone(txs), 1, barrier), budget, txs[:128])
	}
	mixed := slices.Insert(slices.Clone(txs), 1, child)
	check(fair, mixed, budget, mixed[:128])
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = fair.PrepareProposal(ctx, &abci.RequestPrepareProposal{Height: 1, Txs: txs, MaxTxBytes: budget}); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation", err)
	}

	t.Run("occupied output", func(t *testing.T) {
		// A collision ends the prefix even if this spend would lose the
		// fee auction. Only a prefix longer than one block can be ranked.
		appMust(t, fair.view(func(tx *bolt.Tx, parent State) error {
			for _, tc := range []struct {
				index int
				value []byte
				want  [][]byte
			}{
				{128, []byte{1}, nil},
				{129, []byte{}, slices.Concat(txs[:64], txs[127:129], txs[64:126])},
				{159, []byte{1}, slices.Concat(txs[:64], txs[127:159], txs[64:96])},
			} {
				parent.changes = map[string][]byte{string(coinKey(outputs[tc.index])): tc.value}
				got, err := fairProposal(t.Context(), tx, parent, txs, budget)
				appMust(t, err)
				if (got == nil) != (tc.want == nil) || !slices.EqualFunc(got, tc.want, bytes.Equal) {
					t.Errorf("incorrect prefix for occupied output at candidate %d", tc.index)
				}
			}
			return nil
		}))
	})

	// A failed output lookup must also stop the scan. The normal trial
	// skips that spend, and a healthy peer can process the replacement.
	appMust(t, fair.Store().db.Update(func(tx *bolt.Tx) error {
		_, err := tx.Bucket([]byte("qnr2.tree.data")).CreateBucket(coinKey(outputs[0]))
		return err
	}))
	response, err := fair.CheckTx(t.Context(), &abci.RequestCheckTx{Tx: txs[0]})
	appMust(t, err)
	if response.Code == 0 {
		t.Fatal("admitted a spend with an unreadable output")
	}
	process := func(txs [][]byte) bool {
		t.Helper()
		block := ledgerBlock(s, init.Time, txs...)
		res, err := fair.ProcessProposal(t.Context(), appProposal(appRequest(fair, block)))
		appMust(t, err)
		return res.IsAccepted()
	}
	if process(want) || !process(txs[1:129]) {
		t.Fatal("unexpected proposal validation after output read failure")
	}
	check(fair, txs, budget, txs[1:129])
	appMust(t, fair.Store().db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("qnr2.tree.data")).DeleteBucket(coinKey(outputs[0]))
	}))
	appMust(t, fair.Store().Audit())
	if tip, after := fair.Store().Tip(); after != root || tip.Height() != s.Height() {
		t.Fatal("proposal changed committed tip")
	}
}
