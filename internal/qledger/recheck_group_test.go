package qledger

import (
	"bytes"
	"errors"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	bolt "go.etcd.io/bbolt"
)

func checkGroupViews(t *testing.T, db *bolt.DB, before bolt.Stats, want int) {
	t.Helper()
	after := db.Stats()
	if n := after.TxN - before.TxN; n != want || after.OpenTxN != 0 {
		t.Fatalf("opened %d read transactions, want %d, still open %d", n, want, after.OpenTxN)
	}
}

func checkGroupCodes(t *testing.T, a *Application, txs [][]byte, views int, codes ...uint32) []*abci.ResponseCheckTx {
	t.Helper()
	before := a.store.db.Stats()
	got, err := a.RecheckGroup(txs)
	appMust(t, err)
	checkGroupViews(t, a.store.db, before, views)
	if len(got) != len(txs) || len(got) != len(codes) {
		t.Fatalf("got %d results for %d requests", len(got), len(txs))
	}
	seen := make(map[*abci.ResponseCheckTx]bool)
	for i, result := range got {
		if result == nil || seen[result] || result.Code != codes[i] {
			t.Fatalf("result %d must be a fresh response with code %d, got %v", i, codes[i], result)
		}
		seen[result] = true
	}
	return got
}

func recheckGrantSpend(t *testing.T, a *Application) []byte {
	t.Helper()
	state, _ := a.store.Tip()
	grant := utxo.Outpoint{TxID: digest("grant", state.network[:], make([]byte, 4))}
	coin, err := a.store.Lookup(grant)
	appMust(t, err)
	spend, _ := signLedger(t, state, grant, coin, 9)
	return spend
}

func TestRecheckGroupIndependentTrials(t *testing.T) {
	for _, resident := range []bool{false, true} {
		a, req, child := admissionSpend(t, resident)
		parent := req.Txs[0]
		other := recheckGrantSpend(t, a)
		bad := bytes.Clone(parent)
		bad[len(bad)-mldsa65.SignatureSize] ^= 1
		// The conflicting spend and both copies of the parent are valid
		// independently. The child cannot see any of their trial writes.
		txs := [][]byte{parent, parent, other, bad, child, nil, parent[:1], child}
		codes := []uint32{0, 0, 0, 1, 1, 1, 1, 1}
		for n := 1; n <= len(txs); n++ {
			checkGroupCodes(t, a, txs[:n], 1, codes[:n]...)
		}
		_, err := a.FinalizeBlock(t.Context(), req)
		appMust(t, err)
		pending := checkGroupCodes(t, a, txs, 1, codes...)
		_, err = a.Commit(t.Context(), nil)
		appMust(t, err)
		current := checkGroupCodes(t, a, txs, 1, 1, 1, 1, 1, 0, 1, 1, 0)
		if pending[0].Code != 0 || pending[4].Code != 1 || pending[3] == current[3] {
			t.Fatal("a later call reused a prior response")
		}
		before := a.store.db.Stats()
		checkAdmission(t, a, parent, false, nil)
		checkAdmission(t, a, child, true, nil)
		checkGroupViews(t, a.store.db, before, 4)
		appMust(t, a.store.Audit())
		appMust(t, a.Close())
		if got, err := a.RecheckGroup(txs); got != nil || err != bolt.ErrDatabaseNotOpen {
			t.Fatal("closed ledger returned results or masked its error", err)
		}
	}
}

func TestRecheckGroupBounds(t *testing.T) {
	a, req, _ := admissionSpend(t, true)
	tx := req.Txs[0]
	half := make([]byte, 128<<10)
	exact := [][]byte{half, half[:len(half)-len(tx)], tx}
	before := a.store.db.Stats()
	for _, txs := range [][][]byte{nil, {}, make([][]byte, 9), {make([]byte, (256<<10)+1)}, {half, half, {1}}} {
		if got, err := a.RecheckGroup(txs); got != nil || err == nil {
			t.Fatal("invalid group returned results or no error", err)
		}
	}
	checkGroupViews(t, a.store.db, before, 0)
	checkGroupCodes(t, a, exact, 1, 1, 1, 0)
	checkGroupCodes(t, a, [][]byte{make([]byte, 256<<10)}, 1, 1)
}

func TestRecheckGroupBeforeInit(t *testing.T) {
	a := testApplication(t, t.TempDir()+"/uninitialized.db")
	txs := [][]byte{recheckGrantSpend(t, a), nil}
	checkGroupCodes(t, a, txs, 0, 1, 1)
	_, failure := a.FinalizeBlock(t.Context(), nil)
	if !errors.Is(failure, utxo.ErrUninitialized) {
		t.Fatal("missing initialization halt", failure)
	}
	if got, err := a.RecheckGroup(txs); got != nil || err != failure {
		t.Fatal("treated a fatal initialization error as normal rejection", err)
	}
}

func TestRecheckGroupExactPin(t *testing.T) {
	// Use the disk index so a resident transaction version cannot mask
	// a missing byte-for-byte journal check.
	f := makeWallet(t)
	a := packedApplication(t, t.TempDir()+"/packed.db", f, createPacked)
	s := a.store
	state, _ := s.Tip()
	point := f.points[2]
	coin, err := s.Lookup(point)
	appMust(t, err)
	spend, _ := signLedger(t, state, point, coin, 8)
	txs := [][]byte{spend, spend}
	checkGroupCodes(t, a, txs, 1, 0, 0)
	// Each trial also gets its own reward claim slots and counters.
	_, key := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	claim, err := qclaims.Sign(key, state.network, 0, utxo.Amount{}, utxo.AmountFromUint64(10))
	appMust(t, err)
	bad := bytes.Clone(claim)
	bad[len(bad)-1] ^= 1
	checkGroupCodes(t, a, [][]byte{claim, bad, claim, spend}, 1, 0, 1, 0, 0)
	reject := func() {
		t.Helper()
		before := s.db.Stats()
		if got, err := a.RecheckGroup(txs); got != nil || err != errStore {
			t.Fatal("returned results or masked a stale checkpoint", err)
		}
		checkGroupViews(t, s.db, before, 1)
	}
	s.tip.root[0] ^= 1
	reject()
	s.tip.root[0] ^= 1
	checkGroupCodes(t, a, txs, 1, 0, 0)
	// Same decoded row, root and height, different valid physical bytes.
	row := s.tip.row
	literal := testEnvelope(rowLiteral, len(row), row)
	appMust(t, s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(packedJournal).Put(heightKey(state.Height()), literal)
	}))
	reject()
	checkAdmission(t, a, spend, false, errStore)
}

func TestRecheckGroupRecordError(t *testing.T) {
	// Use a disk index. Its tip and journal still pin when an individual
	// record is inconsistent with the authenticated tree.
	for _, key := range []string{"input", "id", "output"} {
		t.Run(key, func(t *testing.T) {
			a, req, _ := admissionSpend(t, false)
			s := a.Store()
			state, _ := s.Tip()
			input := utxo.Outpoint{TxID: digest("grant", state.network[:], make([]byte, 4))}
			coin, err := s.Lookup(input)
			appMust(t, err)
			spend, output := signLedger(t, state, input, coin, 9)
			txs := [][]byte{req.Txs[0], spend}
			checkGroupCodes(t, a, txs, 1, 0, 0)
			bad := map[string][]byte{"input": coinKey(input), "id": idKey(output.TxID), "output": coinKey(output)}[key]
			appMust(t, s.db.Update(func(tx *bolt.Tx) error {
				return tx.Bucket([]byte("qnr2.tree.data")).Put(bad, []byte{1})
			}))
			var readErr error
			appMust(t, a.committedView(func(tx *bolt.Tx, st State) error {
				_, readErr = st.reader(tx)(bad)
				return nil
			}))
			if readErr == nil {
				t.Fatal("expected a record integrity error after a successful pin")
			}
			if got, err := a.RecheckGroup(txs); got != nil || !errors.Is(err, readErr) {
				t.Fatalf("expected no results and %v, got %v, %v", readErr, got, err)
			}
			if got, err := a.RecheckGroup(txs[1:]); got != nil || !errors.Is(err, readErr) {
				t.Fatal("a singleton half lost its read error", err)
			}
			// Existing per-entry checks and proposal selection still reject
			// the affected payment independently.
			checkAdmission(t, a, spend, false, nil)
			if key != "input" {
				proposal, err := a.PrepareProposal(t.Context(), &abci.RequestPrepareProposal{
					Height: 1, Txs: [][]byte{spend, req.Txs[0]}, MaxTxBytes: utxo.MaxBlockTxBytes,
				})
				appMust(t, err)
				if len(proposal.Txs) != 1 || !bytes.Equal(proposal.Txs[0], req.Txs[0]) {
					t.Fatal("a failed candidate changed proposal selection")
				}
			}
		})
	}
}
