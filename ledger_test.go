package utxo

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	bolt "go.etcd.io/bbolt"
)

type testKey struct {
	packed [mldsa65.PublicKeySize]byte
	secret *mldsa65.PrivateKey
}

func fixtureKey(firstByte byte) testKey {
	// These deterministic seeds are for local tests only.
	public, secret := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{firstByte})
	return testKey{packed: [mldsa65.PublicKeySize]byte(public.Bytes()), secret: secret}
}

func testCoins(quantity uint64) Amount {
	hi, lo := bits.Mul64(quantity, AtomicUnitsPerQBTC)
	return Amount{lo: lo, hi: hi}
}

func (key testKey) output(amount Amount) Output {
	return Output{Amount: amount, ConditionType: ConditionMLDSA65, OwnerID: OwnerID(key.packed)}
}

type fixture struct {
	genesis Genesis
	alice   testKey
	bob     testKey
	input   Outpoint
}

func newFixture() fixture {
	alice, bob := fixtureKey(1), fixtureKey(2)
	genesis := Genesis{
		NetworkID:   Hash{0x11, 0x22},
		Allocations: []Output{alice.output(testCoins(100))},
	}
	return fixture{genesis: genesis, alice: alice, bob: bob, input: Outpoint{TxID: GenesisTxID(genesis.NetworkID)}}
}

func (f fixture) transfer(t *testing.T) []byte {
	t.Helper()
	body := Body{
		NetworkID: f.genesis.NetworkID,
		Inputs:    []Outpoint{f.input},
		Outputs:   []Output{f.bob.output(testCoins(10)), f.alice.output(testCoins(89))},
	}
	return signed(t, body, f.genesis.Allocations, []testKey{f.alice}, SpendContext, false)
}

func signed(t testing.TB, body Body, previous []Output, signers []testKey, context string, randomized bool) []byte {
	t.Helper()
	tx := Transaction{Body: body, Witnesses: make([]Witness, len(signers))}
	for index, key := range signers {
		message, err := SpendMessage(body, uint32(index), previous[index])
		if err != nil {
			t.Fatal(err)
		}
		tx.Witnesses[index].PublicKey = key.packed
		if err := mldsa65.SignTo(key.secret, message, []byte(context), randomized, tx.Witnesses[index].Signature[:]); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := EncodeTransaction(tx)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func openInitialized(t *testing.T, path string, genesis Genesis) *Ledger {
	t.Helper()
	l, err := Open(path, genesis)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	if _, err := l.InitChain(genesis); err != nil {
		t.Fatal(err)
	}
	return l
}

func snapshot(t *testing.T, l *Ledger) Snapshot {
	t.Helper()
	s, err := l.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func assertUnchanged(t *testing.T, l *Ledger, before Snapshot) {
	t.Helper()
	after := snapshot(t, l)
	if before.State != after.State || !maps.Equal(before.UTXOs, after.UTXOs) {
		t.Fatalf("state changed: before %+v, after %+v", before, after)
	}
}

func TestBaselineTransfer(t *testing.T) {
	f := newFixture()
	path := filepath.Join(t.TempDir(), "ledger.db")
	l := openInitialized(t, path, f.genesis)
	before := snapshot(t, l)
	raw := f.transfer(t)
	txID, _, err := TransactionIDs(raw)
	if err != nil || len(raw) != 5433 {
		t.Fatalf("length %d, IDs error %v", len(raw), err)
	}

	block := Block{Height: 1, Hash: Hash{1}, Transactions: [][]byte{raw}}
	if err := l.CheckTransaction(raw); err != nil {
		t.Fatal(err)
	}
	wantResult, err := l.ValidateProposal(block.Height, block.Transactions)
	if err != nil {
		t.Fatal(err)
	}
	assertUnchanged(t, l, before)
	result, err := l.CommitBlock(block)
	if err != nil || result != wantResult || result.TransactionCount != 1 {
		t.Fatalf("commit %+v, want %+v, error %v", result, wantResult, err)
	}
	after := snapshot(t, l)
	want := map[Outpoint]Output{
		{TxID: txID, Index: 0}: f.bob.output(testCoins(10)),
		{TxID: txID, Index: 1}: f.alice.output(testCoins(89)),
	}
	if !maps.Equal(after.UTXOs, want) || after.BurnedFees != testCoins(1) ||
		after.GenesisSupply != testCoins(100) || after.Height != 1 || after.LastBlockHash != block.Hash {
		t.Fatalf("unexpected committed state %+v", after)
	}
	if err := l.CheckTransaction(raw); !errors.Is(err, ErrOutpoint) {
		t.Fatalf("check for collision with a committed output: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l, err = Open(path, f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if replay, err := l.CommitBlock(block); err != nil || replay != result {
		t.Fatalf("replay %+v, want %+v, error %v", replay, result, err)
	}
	wrongHash := block
	wrongHash.Hash = Hash{2}
	if _, err := l.CommitBlock(wrongHash); !errors.Is(err, ErrConflictingBlock) {
		t.Fatalf("conflicting block: %v", err)
	}
	missingData := block
	missingData.Transactions = nil
	if _, err := l.CommitBlock(missingData); !errors.Is(err, ErrConflictingBlock) {
		t.Fatalf("conflicting transaction data: %v", err)
	}
	if _, err := l.CommitBlock(Block{Height: 3}); !errors.Is(err, ErrHeight) {
		t.Fatalf("height gap: %v", err)
	}
	if _, err := l.InitChain(f.genesis); !errors.Is(err, ErrHeight) {
		t.Fatalf("late initialization: %v", err)
	}
	assertUnchanged(t, l, after)

	empty, err := l.CommitBlock(Block{Height: 2, Hash: Hash{3}})
	if err != nil || empty.TransactionCount != 0 || empty.AppHash == result.AppHash {
		t.Fatalf("empty block %+v, error %v", empty, err)
	}
	if _, err := l.CommitBlock(block); !errors.Is(err, ErrHeight) {
		t.Fatalf("older replay: %v", err)
	}
}

func assertHex(t *testing.T, actual Hash, expected string) {
	t.Helper()
	if hex.EncodeToString(actual[:]) != expected {
		t.Fatalf("got %x, want %s", actual, expected)
	}
}

func TestOrderedExecution(t *testing.T) {
	f := newFixture()
	l := openInitialized(t, filepath.Join(t.TempDir(), "ledger.db"), f.genesis)
	parent := f.transfer(t)
	parentID, _, err := TransactionIDs(parent)
	if err != nil {
		t.Fatal(err)
	}
	conflictBody := Body{
		NetworkID: f.genesis.NetworkID,
		Inputs:    []Outpoint{f.input},
		Outputs:   []Output{f.bob.output(testCoins(99))},
	}
	conflict := signed(t, conflictBody, f.genesis.Allocations, []testKey{f.alice}, SpendContext, false)
	if err := l.CheckTransaction(conflict); err != nil {
		t.Fatalf("conflicting spend must be valid before selecting the parent: %v", err)
	}
	prev := []Output{f.alice.output(testCoins(89)), f.bob.output(testCoins(10))}
	body := Body{
		NetworkID: f.genesis.NetworkID,
		Inputs:    []Outpoint{{TxID: parentID, Index: 1}, {TxID: parentID, Index: 0}},
		Outputs:   []Output{f.bob.output(testCoins(98)), f.alice.output(testCoins(1))},
	}
	child := signed(t, body, prev, []testKey{f.alice, f.bob}, SpendContext, false)
	invalidChild := signed(t, body, prev, []testKey{f.alice, f.bob}, "wrong", false)
	otherWitnesses := signed(t, body, prev, []testKey{f.alice, f.bob}, SpendContext, true)
	childID, childTransport, err := TransactionIDs(child)
	if err != nil {
		t.Fatal(err)
	}
	alternateID, alternateTransport, err := TransactionIDs(otherWitnesses)
	if err != nil || alternateID != childID || alternateTransport == childTransport {
		t.Fatalf("alternate witnesses changed body ID or preserved transport ID: %v", err)
	}
	if err := l.CheckTransaction(child); !errors.Is(err, ErrInput) {
		t.Fatalf("mempool check of uncommitted input: %v", err)
	}

	before := snapshot(t, l)
	for _, tc := range []struct {
		name string
		txs  [][]byte
		err  error
	}{
		{"reverse", [][]byte{child, parent}, ErrInput},
		{"duplicate body including valid alternate witnesses", [][]byte{parent, child, otherWitnesses}, ErrOutpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := l.ValidateProposal(1, tc.txs); !errors.Is(err, tc.err) {
				t.Fatalf("proposal rejection: %v", err)
			}
			if _, err := l.CommitBlock(Block{Height: 1, Transactions: tc.txs}); !errors.Is(err, tc.err) {
				t.Fatalf("block rejection: %v", err)
			}
			assertUnchanged(t, l, before)
		})
	}

	ordered := [][]byte{parent, otherWitnesses}
	candidates := [][]byte{child, parent, conflict, parent, invalidChild, otherWitnesses, child}
	selected, err := l.PrepareProposal(candidates, MaxBlockTxBytes)
	if err != nil || !reflect.DeepEqual(selected, ordered) {
		t.Fatalf("prepared %d transactions, error %v", len(selected), err)
	}
	selected, err = l.PrepareProposal(ordered, uint64(len(parent)))
	if err != nil || len(selected) != 1 || !bytes.Equal(selected[0], parent) {
		t.Fatalf("engine byte budget selected %d transactions, error %v", len(selected), err)
	}
	assertUnchanged(t, l, before)
	if _, err := l.CommitBlock(Block{Height: 1, Hash: Hash{1}, Transactions: ordered}); err != nil {
		t.Fatal(err)
	}
	after := snapshot(t, l)
	want := map[Outpoint]Output{
		{TxID: childID, Index: 0}: body.Outputs[0],
		{TxID: childID, Index: 1}: body.Outputs[1],
	}
	if after.BurnedFees != testCoins(1) || !maps.Equal(after.UTXOs, want) {
		t.Fatalf("unexpected post-state %+v", after)
	}
	if err := l.CheckTransaction(parent); !errors.Is(err, ErrInput) {
		t.Fatalf("rebroadcast of spent output: %v", err)
	}
}

func TestAppHashIndependentOfOutputInsertionOrder(t *testing.T) {
	f := newFixture()
	f.genesis.Allocations = []Output{f.alice.output(testCoins(6)), f.bob.output(testCoins(9))}
	paymentA := f.bob.output(testCoins(5))
	paymentB := f.alice.output(testCoins(7))
	a := signed(t, Body{
		NetworkID: f.genesis.NetworkID, Inputs: []Outpoint{f.input}, Outputs: []Output{paymentA},
	}, f.genesis.Allocations[:1], []testKey{f.alice}, SpendContext, false)
	b := signed(t, Body{
		NetworkID: f.genesis.NetworkID, Inputs: []Outpoint{{TxID: f.input.TxID, Index: 1}}, Outputs: []Output{paymentB},
	}, f.genesis.Allocations[1:], []testKey{f.bob}, SpendContext, false)
	dir := t.TempDir()
	states := make([]Snapshot, 0, 2)
	for i, transactions := range [][][]byte{{a, b}, {b, a}} {
		path := filepath.Join(dir, fmt.Sprintf("ledger-%d.db", i))
		l := openInitialized(t, path, f.genesis)
		block := Block{Height: 1, Hash: Hash{byte(i + 1)}, Transactions: transactions}
		commit, err := l.CommitBlock(block)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(path, f.genesis)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reopened.Close() })
		saved := snapshot(t, reopened)
		if saved.AppHash != commit.AppHash || saved.Height != 1 || saved.GenesisSupply != testCoins(15) ||
			saved.BurnedFees != testCoins(3) || saved.TransactionCount != 2 || saved.LastBlockHash != block.Hash {
			t.Fatalf("unexpected reopened ledger state: %+v", saved.State)
		}
		states = append(states, saved)
	}

	if states[0].AppHash != states[1].AppHash || !maps.Equal(states[0].UTXOs, states[1].UTXOs) || len(states[0].UTXOs) != 2 {
		t.Fatal("reversing independent transaction order changed the committed state")
	}
}

func TestKeyedReadsReportInvalidRecords(t *testing.T) {
	f := newFixture()
	other := Outpoint{TxID: f.input.TxID, Index: 1}
	previous := f.alice.output(testCoins(10))
	f.genesis.Allocations = append(f.genesis.Allocations, previous)
	good := f.transfer(t)
	body := Body{NetworkID: f.genesis.NetworkID, Inputs: []Outpoint{other}, Outputs: []Output{previous}}
	bad := signed(t, body, []Output{previous}, []testKey{f.alice}, SpendContext, false)
	for _, test := range []struct {
		name         string
		replaceValue func(*bolt.Bucket, []byte) error
	}{
		{"short value", func(store *bolt.Bucket, key []byte) error { return store.Put(key, []byte{1}) }},
		{"empty value", func(store *bolt.Bucket, key []byte) error { return store.Put(key, nil) }},
		{"nested bucket", func(store *bolt.Bucket, key []byte) error {
			if err := store.Delete(key); err != nil {
				return err
			}
			_, err := store.CreateBucket(key)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			l := openInitialized(t, filepath.Join(t.TempDir(), "ledger.db"), f.genesis)
			if err := l.update(func(tx *bolt.Tx) error {
				return test.replaceValue(tx.Bucket(ledgerBucket), appendOutpoint(nil, other))
			}); err != nil {
				t.Fatal(err)
			}
			if err := l.CheckTransaction(good); err != nil {
				t.Fatalf("check unrelated valid spend: %v", err)
			}
			if err := l.CheckTransaction(bad); !errors.Is(err, errStorage) {
				t.Fatalf("check malformed input record: %v", err)
			}
			if selected, err := l.PrepareProposal([][]byte{good, bad}, MaxBlockTxBytes); !errors.Is(err, errStorage) || len(selected) != 0 {
				t.Fatalf("malformed input record returned %d transactions, error %v", len(selected), err)
			}
		})
	}
}

func TestDeltaCommitPreservesV2(t *testing.T) {
	f := newFixture()
	funding := f.genesis.Allocations[0]
	for range 256 {
		f.genesis.Allocations = append(f.genesis.Allocations, f.bob.output(testCoins(1)))
	}
	f.input.Index = 256
	f.genesis.Allocations[f.input.Index] = funding
	path := filepath.Join(t.TempDir(), "ledger.db")
	l, err := Open(path, f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := l.InitChain(f.genesis); err != nil {
		t.Fatal(err)
	}
	expected := snapshot(t, l)

	signSpend := func(input Outpoint, previous, next Output, signer testKey) ([]byte, Outpoint) {
		t.Helper()
		body := Body{NetworkID: f.genesis.NetworkID, Inputs: []Outpoint{input}, Outputs: []Output{next}}
		raw := signed(t, body, []Output{previous}, []testKey{signer}, SpendContext, false)
		id, _, err := TransactionIDs(raw)
		if err != nil {
			t.Fatal(err)
		}
		return raw, Outpoint{TxID: id}
	}
	intermediate, received, settled := f.alice.output(testCoins(99)), f.bob.output(testCoins(98)), f.alice.output(testCoins(97))
	parent, temporary := signSpend(f.input, funding, intermediate, f.alice)
	child, payment := signSpend(temporary, intermediate, received, f.alice)
	later, change := signSpend(payment, received, settled, f.bob)

	steps := []struct {
		transactions [][]byte
		spent        Outpoint
		created      Outpoint
		output       Output
		fee          Amount
	}{
		{[][]byte{parent, child}, f.input, payment, received, testCoins(2)},
		{[][]byte{later}, payment, change, settled, testCoins(1)},
		{},
	}
	for index, step := range steps {
		height := uint64(index + 1)
		block := Block{Height: height, Hash: Hash{byte(height)}, Transactions: step.transactions}
		before := snapshot(t, l)
		if len(step.transactions) != 0 {
			delete(expected.UTXOs, step.spent)
			expected.UTXOs[step.created] = step.output
		}
		expected.Height = height
		expected.BurnedFees, err = expected.BurnedFees.Add(step.fee)
		if err != nil {
			t.Fatal(err)
		}
		expected.TransactionCount = uint32(len(step.transactions))
		expected.LastBlockHash = block.Hash
		expected.AppHash = stateHash(expected.State, expected.UTXOs)
		want := expected.State.blockResult()
		if got, err := l.ValidateProposal(height, step.transactions); err != nil || got != want {
			t.Fatalf("validate height %d: got %+v, want %+v, error %v", height, got, want, err)
		}
		if got, err := l.PreviewBlock(block); err != nil || got != want {
			t.Fatalf("preview height %d: got %+v, want %+v, error %v", height, got, want, err)
		}
		assertUnchanged(t, l, before)
		if got, err := l.CommitBlock(block); err != nil || got != want {
			t.Fatalf("commit height %d: got %+v, want %+v, error %v", height, got, want, err)
		}
		if height == 1 {
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(path, f.genesis)
			if err != nil {
				t.Fatal(err)
			}
			l = reopened
			assertUnchanged(t, l, expected)
		}
		if got, err := l.CommitBlock(block); err != nil || got != want {
			t.Fatalf("replay height %d: got %+v, want %+v, error %v", height, got, want, err)
		}
		assertUnchanged(t, l, expected)
		t.Logf("height %d: AppHash %x, transactions %d, burned fees %s",
			height, want.AppHash, want.TransactionCount, expected.BurnedFees)
	}
}

func TestProcessRecovery(t *testing.T) {
	f := newFixture()
	path, stage := os.Getenv("QBTC_TEST_LEDGER_PATH"), os.Getenv("QBTC_TEST_LEDGER_STAGE")
	if path != "" {
		l, err := Open(path, f.genesis)
		if err != nil {
			t.Fatal(err)
		}
		if stage == "initializing" {
			// Exit with a partial genesis write inside an uncommitted database transaction.
			tx, err := l.db.Begin(true)
			if err != nil {
				t.Fatal(err)
			}
			store, err := tx.CreateBucket(ledgerBucket)
			if err != nil {
				t.Fatal(err)
			}
			key := appendOutpoint(nil, f.input)
			value := appendOutput(nil, f.genesis.Allocations[0])
			if err := store.Put(key, value); err != nil {
				t.Fatal(err)
			}
			os.Exit(17)
		}
		if _, err := l.InitChain(f.genesis); err != nil {
			t.Fatal(err)
		}
		if stage == "initialized" {
			os.Exit(17)
		}
		block := Block{Height: 1, Hash: Hash{1}, Transactions: [][]byte{f.transfer(t)}}
		if _, err := l.ValidateProposal(1, block.Transactions); err != nil {
			t.Fatal(err)
		}
		if stage == "evaluated" {
			os.Exit(17)
		}
		if _, err := l.CommitBlock(block); err != nil {
			t.Fatal(err)
		}
		os.Exit(17) // Model termination after the durable write, before a caller receives an acknowledgment.
	}

	path = filepath.Join(t.TempDir(), "restart.db")
	for _, tc := range []struct {
		stage       string
		initialized bool
		height      uint64
	}{
		{"initializing", false, 0},
		{"initialized", true, 0},
		{"evaluated", true, 0},
		{"committed", true, 1},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestProcessRecovery$")
			cmd.Env = append(os.Environ(), "QBTC_TEST_LEDGER_PATH="+path, "QBTC_TEST_LEDGER_STAGE="+tc.stage)
			out, err := cmd.CombinedOutput()
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 17 {
				t.Fatalf("child: %v\n%s", err, out)
			}
			l, err := Open(path, f.genesis)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			info, err := l.Info()
			if err != nil || info.Initialized != tc.initialized || info.Height != tc.height {
				t.Fatalf("recovered %+v, error %v", info, err)
			}
			if tc.initialized && tc.height == 0 {
				hash, err := l.InitChain(f.genesis)
				if err != nil || hash != info.AppHash || !info.BurnedFees.IsZero() {
					t.Fatalf("repeated genesis: %x, error %v", hash, err)
				}
			}
			if tc.height == 1 {
				block := Block{Height: 1, Hash: Hash{1}, Transactions: [][]byte{f.transfer(t)}}
				replay, err := l.CommitBlock(block)
				if err != nil || replay.AppHash != info.AppHash || replay.TransactionCount != 1 ||
					snapshot(t, l).BurnedFees != testCoins(1) {
					t.Fatalf("recovery replay %+v, error %v", replay, err)
				}
			}
		})
	}
}

func TestOpenRejectsWireV1LedgerWithoutChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	db, err := bolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Wire v1 metadata uses two eight-byte amounts and a leading schema byte.
	writeErr := db.Update(func(tx *bolt.Tx) error {
		store, err := tx.CreateBucket(ledgerBucket)
		if err != nil {
			return err
		}
		oldMetadata := make([]byte, 189)
		oldMetadata[0] = 1
		return store.Put(metadataKey, oldMetadata)
	})
	closeErr := db.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write v1 state: %v, close: %v", writeErr, closeErr)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if ledger, err := Open(path, newFixture().genesis); err == nil {
		ledger.Close()
		t.Fatal("accepted a v1 ledger")
	} else if !strings.Contains(err.Error(), "unsupported ledger schema 1") {
		t.Fatalf("expected a schema mismatch, got %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("rejecting the ledger changed the old file: %v", err)
	}
}

func TestRejectBurnedFeeOverflowBeforeApplying(t *testing.T) {
	f := newFixture()
	ledger := openInitialized(t, filepath.Join(t.TempDir(), "ledger.db"), f.genesis)
	raw := f.transfer(t)
	before := snapshot(t, ledger)
	err := ledger.viewInitialized(func(store *bolt.Bucket, state State) error {
		// Model the arithmetic boundary independently of genesis conservation.
		state.GenesisSupply = MaxAmount()
		state.BurnedFees = MaxAmount()
		candidate := newExecution(store, state)
		if err := candidate.apply(raw); !errors.Is(err, ErrAmount) {
			t.Fatalf("expected fee overflow, got %v", err)
		}
		if candidate.state != state || len(candidate.changes) != 0 || len(candidate.seen) != 0 {
			t.Fatal("overflow modified the execution view")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertUnchanged(t, ledger, before)
}
