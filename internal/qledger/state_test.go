package qledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

// Reuse only the published fixture keys, grant layout and leap-day timestamp.
func ledgerManifest(t testing.TB) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../docs/protocol/testdata/native-v1/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct{ Manifest string }
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	m, err := hex.DecodeString(v.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	copy(m, "QNR2")
	nonce := sha256.Sum256([]byte("QNR2 ledger example"))
	copy(m[4:36], nonce[:])
	return m
}

func ledgerBlock(s State, at time.Time, txs ...[]byte) Block {
	h := s.height + 1
	b := Block{Height: h, Time: at, Hash: digest("fixture", le.AppendUint64(nil, uint64(h))), Transactions: txs}
	if h > 1 {
		for _, v := range s.validators {
			b.Votes = append(b.Votes, issuance.Vote{Address: v.Address, Power: v.Power, Flag: types.BlockIDFlagCommit})
		}
	}
	return b
}

func applyLedger(t *testing.T, db *Store, b Block) State {
	t.Helper()
	root, err := db.Apply(b)
	if err != nil {
		t.Fatal(b.Height, err)
	}
	s, got := db.Tip()
	if got != root || s.height != b.Height || got == (utxo.Hash{}) {
		t.Fatal("tip mismatch", b.Height)
	}
	if err := db.Audit(); err != nil {
		t.Fatal(b.Height, err)
	}
	return s
}

func rejectLedger(t *testing.T, db *Store, b Block) {
	t.Helper()
	before, root := db.Tip()
	if _, err := db.Apply(b); err == nil {
		t.Fatal("accepted invalid block", b.Height)
	}
	after, got := db.Tip()
	if got != root || after.height != before.height || after.counters != before.counters || after.live != before.live || after.ledger.Totals() != before.ledger.Totals() {
		t.Fatal("rejected block changed state", b.Height)
	}
	if err := db.Audit(); err != nil {
		t.Fatal(err)
	}
}

func signLedger(t testing.TB, s State, p utxo.Outpoint, c Coin, fee uint64) ([]byte, utxo.Outpoint) {
	t.Helper()
	_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	raw, err := SignOne(sk, s.network, p, c, c.Owner, utxo.AmountFromUint64(fee))
	if err != nil {
		t.Fatal(err)
	}
	body := raw[:len(raw)-mldsa65.PublicKeySize-mldsa65.SignatureSize]
	return raw, utxo.Outpoint{TxID: digest("tx", body)}
}

func TestLedgerHistory(t *testing.T) {
	a := utxo.AmountFromUint64
	start := time.Date(2000, 2, 29, 0, 0, 0, 0, time.UTC)
	end := time.Date(2100, 2, 28, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "history.db")
	m := ledgerManifest(t)
	db, err := Open(path, m)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if db != nil {
			db.Close()
		}
	}()
	s, _ := db.Tip()
	owner := s.validators[0].Owner
	grant := utxo.Outpoint{TxID: digest("grant", s.network[:], make([]byte, 4))}
	input, err := db.Lookup(grant)
	if err != nil || input != (Coin{Value: a(100), Owner: owner, First: 1}) {
		t.Fatal(input, err)
	}
	first, p := signLedger(t, s, grant, input, 8)
	s = applyLedger(t, db, ledgerBlock(s, start, first))
	if s.live != a(93) || s.ledger.Totals().Burned != a(8) || s.counters != (qclaims.Counters{}) {
		t.Fatal("height one must burn all fees")
	}
	if _, err := db.Lookup(grant); err == nil {
		t.Fatal("spent grant found")
	}

	// Two sub-threshold transfer fees aggregate to eight. The absent slot earns nothing.
	second, q := signLedger(t, s, p, Coin{Value: a(92), Owner: owner, First: 1}, 4)
	third, r := signLedger(t, s, q, Coin{Value: a(88), Owner: owner, First: 2}, 4)
	b := ledgerBlock(s, start.Add(time.Second), second, third)
	b.Votes[3].Flag = types.BlockIDFlagAbsent
	bad := b
	bad.Transactions = [][]byte{second, second}
	rejectLedger(t, db, bad)
	s = applyLedger(t, db, b)
	reward := a(475334331155161)
	if s.ledger.Totals().Rewards != [4]utxo.Amount{reward, reward, reward, {}} || s.live != a(85) || s.ledger.Totals().Burned != a(13) || s.counters.Fees != [4]utxo.Amount{a(1), a(1), a(1), {}} {
		t.Fatal("pre-expiry split", s.ledger.Totals(), s.counters)
	}
	if _, err := db.Lookup(q); err == nil {
		t.Fatal("intermediate output retained")
	}
	gross := s.ledger.Totals().Gross
	fourth, next := signLedger(t, s, r, Coin{Value: a(84), Owner: owner, First: 2}, 15)
	s = applyLedger(t, db, ledgerBlock(s, end, fourth))
	if s.ledger.Totals().Gross != gross || s.ledger.Totals().Burned != a(24) || s.counters.Fees != [4]utxo.Amount{a(2), a(2), a(2), a(1)} || s.live != a(70) {
		t.Fatal("cutoff split")
	}

	claim := func(slot byte, target uint64) []byte {
		_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{slot + 1})
		raw, err := qclaims.Sign(sk, s.network, slot, a(0), a(target))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	fifth, _ := signLedger(t, s, next, Coin{Value: a(69), Owner: owner, First: 3}, 8)
	at := end.Add(time.Second)
	// Slot three has one atom at the parent. This block's fee cannot fund its claim.
	rejectLedger(t, db, ledgerBlock(s, at, fifth, claim(3, 2)))
	raw := claim(0, 10)
	point := utxo.Outpoint{TxID: digest("claim-id", raw[:69])}
	payment := Coin{Value: a(9), Owner: owner, First: 5}
	spend, last := signLedger(t, s, point, payment, 8)
	rejectLedger(t, db, ledgerBlock(s, at, raw, spend))
	rejectLedger(t, db, ledgerBlock(s, at, raw, raw))
	if _, err := db.Lookup(point); err == nil {
		t.Fatal("uncommitted claim became visible")
	}
	published := ledgerBlock(s, at, raw, fifth)
	s = applyLedger(t, db, published)
	if c, err := db.Lookup(point); err != nil || c != payment {
		t.Fatal("claim output", c, err)
	}
	if s.live != a(71) || s.ledger.Totals().Burned != a(29) || s.counters.Redeemed[0] != a(10) || s.counters.Fees[3] != a(2) {
		t.Fatal("claim accounting")
	}

	before, root := db.Tip()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	foreign := bytes.Clone(m)
	foreign[4] ^= 1
	if other, err := Open(path, foreign); err == nil {
		other.Close()
		t.Fatal("reopened with foreign genesis")
	}
	db, err = Open(path, m)
	if err != nil {
		t.Fatal(err)
	}
	s, got := db.Tip()
	if got != root || s.counters != before.counters || s.height != before.height || s.live != before.live || s.ledger.Totals() != before.ledger.Totals() {
		t.Fatal("changed tip on restart")
	}
	if retry, err := db.Apply(published); err != nil || retry != root {
		t.Fatal("identical retry after restart", err)
	}
	conflict := published
	conflict.Transactions = [][]byte{fifth, raw}
	rejectLedger(t, db, conflict)
	at = at.Add(time.Second)
	rejectLedger(t, db, ledgerBlock(s, at, raw))
	s = applyLedger(t, db, ledgerBlock(s, at, spend, claim(3, 2)))
	if c, err := db.Lookup(last); err != nil || c.Value != a(1) {
		t.Fatal("mature spend", c, err)
	}
	if s.ledger.Totals().Gross != gross || s.live != a(64) || s.ledger.Totals().Burned != a(34) || s.counters.Fees != [4]utxo.Amount{a(4), a(4), a(4), a(3)} {
		t.Fatal("post-expiry accounting")
	}
	rejectLedger(t, db, ledgerBlock(s, at.Add(time.Second), raw))
	_, final := db.Tip()
	if hex.EncodeToString(final[:]) != "03beb3f128bfa19408518c0b8f44ef8366656f803e4aabc78faeb7a61b4b9940" {
		t.Fatalf("history root %x", final)
	}
	if err := db.db.View(func(tx *bolt.Tx) error {
		for _, id := range []utxo.Hash{grant.TxID, q.TxID, point.TxID} {
			data, err := qtree.Get(tx, idKey(id))
			if err != nil || !bytes.Equal(data, []byte{1}) {
				t.Fatal("missing spent ID", id, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyHeaderChangesOnEmptyBlocks(t *testing.T) {
	genesis, err := New(ledgerManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	db, err := bolt.Open(filepath.Join(t.TempDir(), "tree.db"), 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.Update(func(tx *bolt.Tx) error {
		if _, err := qtree.Apply(tx, genesis.changes); err != nil {
			return err
		}
		s := *genesis
		s.changes = nil
		for i := 0; i < 100; i++ {
			b := ledgerBlock(s, genesis.at.Add(time.Duration(i)*time.Second))
			next, writes, err := s.execute(tx, b)
			if err != nil {
				return err
			}
			if len(writes) != 1 || !bytes.Equal(writes["H"], next.header()) || next.live != genesis.live || next.counters != genesis.counters {
				t.Fatal("empty block changed output set", b.Height)
			}
			if _, err := qtree.Apply(tx, writes); err != nil {
				return err
			}
			s = next
		}
		if s.Totals().Rewards[0].IsZero() {
			t.Fatal("no accrued reward")
		}
		return s.auditFull(tx)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSharedVerificationLimit(t *testing.T) {
	// Eight 16-input transfers fit under both transaction count and byte limits.
	// Adding one claim must fail independent of transaction order.
	m := ledgerManifest(t)
	grant := bytes.Clone(m[headerSize : headerSize+grantSize])
	le.PutUint32(m[headerSize-4:], utxo.MaxBlockInputs)
	m = append(m[:headerSize], bytes.Repeat(grant, utxo.MaxBlockInputs)...)
	db, err := Open(filepath.Join(t.TempDir(), "limits.db"), m)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, _ := db.Tip()
	start := s.at
	first := ledgerBlock(s, start)
	s = applyLedger(t, db, first)
	second := ledgerBlock(s, start.Add(time.Second))
	s = applyLedger(t, db, second)
	pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	a := utxo.AmountFromUint64
	owner := s.validators[0].Owner
	coin := Coin{Owner: owner, First: 1, Value: a(100)}
	var txs [][]byte
	for offset := 0; offset < utxo.MaxBlockInputs; offset += utxo.MaxInputs {
		tx := utxo.Transaction{Body: utxo.Body{NetworkID: s.network, Outputs: []utxo.Output{{Amount: a(1599), ConditionType: 1, OwnerID: owner}}}}
		for i := 0; i < utxo.MaxInputs; i++ {
			id := digest("grant", s.network[:], le.AppendUint32(nil, uint32(offset+i)))
			tx.Inputs = append(tx.Inputs, utxo.Outpoint{TxID: id})
		}
		raw, err := utxo.EncodeBody(tx.Body)
		if err != nil {
			t.Fatal(err)
		}
		body := append([]byte("QNR2"), raw...)
		for i := range tx.Inputs {
			var w utxo.Witness
			pk.Pack(&w.PublicKey)
			d := spendDigest(body, uint32(i), coin)
			if err := mldsa65.SignTo(sk, d[:], []byte(spendContext), false, w.Signature[:]); err != nil {
				t.Fatal(err)
			}
			tx.Witnesses = append(tx.Witnesses, w)
		}
		wire, err := utxo.EncodeTransaction(tx)
		if err != nil {
			t.Fatal(err)
		}
		txs = append(txs, append([]byte("QNR2"), wire...))
	}
	claim, err := qclaims.Sign(sk, s.network, 0, a(0), a(2))
	if err != nil {
		t.Fatal(err)
	}
	at := start.Add(2 * time.Second)
	rejectLedger(t, db, ledgerBlock(s, at, append(txs, claim)...))
	rejectLedger(t, db, ledgerBlock(s, at, append([][]byte{claim}, txs...)...))
	last := ledgerBlock(s, at, txs...)
	applyLedger(t, db, last)
	_, expected := db.Tip()

	// Replay a full block of position-bound, multi-input witnesses in
	// both packed profiles. Keep the original signed bytes in the journal.
	for _, resident := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "packed.db")
		candidate, err := CreatePacked(path, m, resident)
		appMust(t, err)
		for _, block := range []Block{first, second, last} {
			applyLedger(t, candidate, block)
		}
		appMust(t, candidate.Close())
		reopened, err := Open(path, m)
		appMust(t, err)
		_, got := reopened.Tip()
		if got != expected || !bytes.Equal(reopened.tip.row, db.tip.row) || reopened.tip.encoded[0] != rowS2 {
			t.Fatal("multi-input journal or root changed after replay")
		}
		appMust(t, reopened.Close())
	}
}

func TestLedgerGenesisPolicy(t *testing.T) {
	m := ledgerManifest(t)
	for name, change := range map[string]func([]byte){
		"legacy":         func(b []byte) { copy(b, "QNR1") },
		"unequal":        func(b []byte) { le.PutUint64(b[44+validatorSize-40:], 2) },
		"reserve":        func(b []byte) { b[headerSize] = byte(issuance.Reserve) },
		"repeated owner": func(b []byte) { copy(b[44+validatorSize-32:], b[44+2*validatorSize-32:44+2*validatorSize]) },
	} {
		bad := bytes.Clone(m)
		change(bad)
		if _, err := New(bad); err == nil {
			t.Fatal(name)
		}
	}
}
