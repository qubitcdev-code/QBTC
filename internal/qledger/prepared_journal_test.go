package qledger

import (
	"bytes"
	"encoding/binary"
	"errors"
	"path/filepath"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	bolt "go.etcd.io/bbolt"
)

// The former streaming encoder provides an independent byte comparison.
func streamedInputs(b Block) ([]byte, error) {
	var buf bytes.Buffer
	if err := binary.Write(&buf, le, blockHeader{b.Hash, b.Time.Unix(), uint32(b.Time.Nanosecond())}); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, le, b.Votes); err != nil {
		return nil, err
	}
	for _, raw := range b.Transactions {
		buf.Write(le.AppendUint32(nil, uint32(len(raw))))
		buf.Write(raw)
	}
	return buf.Bytes(), nil
}

func TestPreparedJournalEncoding(t *testing.T) {
	votes := make([]issuance.Vote, 4)
	votes[2] = issuance.Vote{Address: [20]byte{3}, Power: 1, Flag: 2}
	full := make([][]byte, utxo.MaxBlockInputs)
	for i := range full {
		full[i] = bytes.Repeat([]byte{byte(i)}, utxo.MaxBlockTxBytes/len(full))
	}
	for _, b := range []Block{
		{Height: 1, Time: time.Unix(-1, 999999999)},
		{Height: 2, Votes: votes, Transactions: [][]byte{{1}, {2, 3}}},
		{Height: 3, Votes: votes, Transactions: full},
	} {
		want, err := streamedInputs(b)
		appMust(t, err)
		got, err := encodeBlock(b)
		appMust(t, err)
		if !bytes.Equal(got, want) {
			t.Fatal("execution inputs changed", b.Height)
		}
		// Use the original prefix construction independently of sealRecord.
		parent, root := utxo.Hash{1}, utxo.Hash{2}
		chain := journalChain(parent, root, b.Height, want)
		expected := append(append(root[:], chain[:]...), want...)
		row, err := encodeBlockRow(b)
		appMust(t, err)
		if sealRecord(row, parent, root, b.Height) != chain || !bytes.Equal(row, expected) {
			t.Fatal("journal prefix or inputs changed", b.Height)
		}
		packed, err := packRow(row)
		appMust(t, err)
		plain, err := unpackRow(packed)
		appMust(t, err)
		decoded, err := decodeBlock(b.Height, plain[64:])
		appMust(t, err)
		again, err := streamedInputs(decoded)
		appMust(t, err)
		if !bytes.Equal(plain, expected) || !bytes.Equal(again, want) {
			t.Fatal("journal round trip changed the block", b.Height)
		}
	}
	for _, tc := range []struct {
		block Block
		want  error
	}{
		{Block{Height: 0}, errInvalid},
		{Block{Height: 1, Votes: votes}, errInvalid},
		{Block{Height: 2}, errInvalid},
		{Block{Height: 1, Transactions: append(full, []byte{1})}, errInvalid},
		{Block{Height: 1, Transactions: [][]byte{nil}}, utxo.ErrBlockLimit},
		{Block{Height: 1, Transactions: [][]byte{make([]byte, utxo.MaxBlockTxBytes), {1}}}, utxo.ErrBlockLimit},
	} {
		if row, err := encodeBlockRow(tc.block); row != nil || !errors.Is(err, tc.want) {
			t.Fatal("unexpected encoding result", len(row), err)
		}
	}
}

func TestPreparedJournalOwnership(t *testing.T) {
	for name, packed := range map[string]bool{"plain": false, "packed": true} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger")
			if packed {
				appMust(t, packedFixture(t, path, true).Close())
			}
			a := testApplication(t, path)
			_, init := appProfile(t)
			_, err := a.InitChain(t.Context(), init)
			appMust(t, err)
			s := a.Store()
			state, _ := s.Tip()
			_, err = a.FinalizeBlock(t.Context(), appRequest(a, ledgerBlock(state, state.at)))
			appMust(t, err)
			_, err = a.Commit(t.Context(), nil)
			appMust(t, err)

			state, _ = s.Tip()
			grant := utxo.Outpoint{TxID: digest("grant", state.network[:], make([]byte, 4))}
			coin, err := s.Lookup(grant)
			appMust(t, err)
			first, point := signLedger(t, state, grant, coin, 8)
			second, _ := signLedger(t, state, point, Coin{utxo.AmountFromUint64(92), coin.Owner, 2}, 4)
			b := ledgerBlock(state, state.at.Add(time.Second), first, second)
			req := appRequest(a, b)
			raw, err := req.Marshal()
			appMust(t, err)
			var original abci.RequestFinalizeBlock
			appMust(t, original.Unmarshal(raw))
			inputs, err := streamedInputs(b)
			appMust(t, err)
			res, err := a.FinalizeBlock(t.Context(), req)
			appMust(t, err)
			row, _ := record(s.tip.chain, utxo.Hash(res.AppHash), b.Height, inputs)
			decision := fingerprint(digest("request", raw), row)
			disk := row
			if packed {
				disk, err = packRow(row)
				appMust(t, err)
				if disk[0] != rowS2 {
					t.Fatal("expected a compressed preview")
				}
			}
			req.Txs[0][0] ^= 1
			req.Hash[0] ^= 1
			req.ProposerAddress[0] ^= 1
			req.DecidedLastCommit.Votes[0].Validator.Address[0] ^= 1
			res.AppHash[0] ^= 1
			p := a.pending
			if p == nil || !bytes.Equal(p.next.row, row) || !bytes.Equal(p.next.diskRow(), disk) ||
				!bytes.Equal(p.decision[:], decision) {
				t.Fatal("preview does not own the expected bytes")
			}
			appMust(t, s.Audit())
			if _, err := a.CheckDecision(&original); !errors.Is(err, utxo.ErrHeight) {
				t.Fatal("unpublished decision is visible", err)
			}
			_, err = a.FinalizeBlock(t.Context(), &original)
			appMust(t, err)
			_, err = a.Commit(t.Context(), nil)
			appMust(t, err)
			appMust(t, a.Close())
			reopened := testApplication(t, path)
			_, err = reopened.CheckDecision(&original)
			appMust(t, err)
			if !bytes.Equal(reopened.store.tip.diskRow(), disk) {
				t.Fatal("persisted bytes differ from the preview")
			}
		})
	}
}

func TestPreparedJournalLayoutMismatch(t *testing.T) {
	for name, packed := range map[string]bool{"plain": false, "packed": true} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger")
			if packed {
				appMust(t, packedFixture(t, path, true).Close())
			}
			a := testApplication(t, path)
			_, init := appProfile(t)
			_, err := a.InitChain(t.Context(), init)
			appMust(t, err)
			s := a.Store()
			before, root := s.Tip()
			req := appRequest(a, ledgerBlock(before, before.at))
			_, err = a.FinalizeBlock(t.Context(), req)
			appMust(t, err)
			if packed {
				a.pending.next.encoded = nil
			} else {
				a.pending.next.encoded, err = packRow(a.pending.next.row)
				appMust(t, err)
			}
			if _, err = a.Commit(t.Context(), nil); !errors.Is(err, utxo.ErrCommitUncertain) || !errors.Is(err, errStore) {
				t.Fatal("unexpected commit result", err)
			}
			appMust(t, s.db.View(func(tx *bolt.Tx) error {
				j, err := journalFor(tx)
				if err != nil || j.Get(heightKey(1)) != nil || tx.Bucket(decisions).Get(heightKey(1)) != nil {
					return errStore
				}
				return nil
			}))
			appMust(t, a.Close())
			reopened := testApplication(t, path)
			if state, got := reopened.Store().Tip(); state.height != 0 || got != root {
				t.Fatal("failed commit changed the database")
			}
		})
	}
}

func fullJournalBlock(b *testing.B) Block {
	b.Helper()
	state, err := New(ledgerManifest(b))
	if err != nil {
		b.Fatal(err)
	}
	block := ledgerBlock(*state, state.at)
	coin := Coin{utxo.AmountFromUint64(100), state.validators[0].Owner, 1}
	for i := range utxo.MaxBlockInputs {
		point := utxo.Outpoint{TxID: digest("grant", state.network[:], le.AppendUint32(nil, uint32(i)))}
		raw, _ := signLedger(b, *state, point, coin, 8)
		block.Transactions = append(block.Transactions, raw)
	}
	return block
}

// Include the record prefix and journal digest on both sides. Generate
// full-size signed transactions outside the timed encoding loops.
func BenchmarkPreparedJournal(b *testing.B) {
	block := fullJournalBlock(b)
	parent, root := utxo.Hash{1}, utxo.Hash{2}
	b.Run("stream", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			data, err := streamedInputs(block)
			if err != nil {
				b.Fatal(err)
			}
			_, _ = record(parent, root, block.Height, data)
		}
	})
	b.Run("prepared", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			row, err := encodeBlockRow(block)
			if err != nil {
				b.Fatal(err)
			}
			sealRecord(row, parent, root, block.Height)
		}
	})
}
