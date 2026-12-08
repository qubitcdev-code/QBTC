package utxo

import (
	"bytes"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

func (key testKey) output(amount uint64) Output {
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
		Allocations: []Output{alice.output(100 * AtomicUnitsPerQBTC)},
	}
	return fixture{genesis: genesis, alice: alice, bob: bob, input: Outpoint{TxID: GenesisTxID(genesis.NetworkID)}}
}

func (f fixture) transfer(t *testing.T) []byte {
	t.Helper()
	body := Body{
		NetworkID: f.genesis.NetworkID,
		Inputs:    []Outpoint{f.input},
		Outputs:   []Output{f.bob.output(10 * AtomicUnitsPerQBTC), f.alice.output(89 * AtomicUnitsPerQBTC)},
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
	txID, transportID, err := TransactionIDs(raw)
	if err != nil || len(raw) != 5417 {
		t.Fatalf("length %d, IDs error %v", len(raw), err)
	}
	// Fixed hashes were computed with independent struct packing and SHA-256.
	assertHex(t, f.input.TxID, "47d2d3ba88aad78b4cdc2225ec231a1baac16e4a0a2a761c428bb3bcef2265b8")
	assertHex(t, before.AppHash, "6c6c3c7e2a6c7d2beea099b353b2fce0a17aa9f916a5efb7d5a5c6c8ed24eb22")
	assertHex(t, txID, "c70879012844c4ec13aaf22969ee4a04bfcf6343e3d272548c36ec9868b57820")
	assertHex(t, transportID, "cd494ed72c07be2b3564e477f5eb465759ab0b18d3832ad976545cc1e9b42fb9")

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
	assertHex(t, result.AppHash, "42835f923c008dadcd217d12691ba06f7a9fcedc0170ff45e545ddb7e3124eed")
	after := snapshot(t, l)
	want := map[Outpoint]Output{
		{TxID: txID, Index: 0}: f.bob.output(10 * AtomicUnitsPerQBTC),
		{TxID: txID, Index: 1}: f.alice.output(89 * AtomicUnitsPerQBTC),
	}
	if !maps.Equal(after.UTXOs, want) || after.BurnedFees != AtomicUnitsPerQBTC ||
		after.GenesisSupply != 100*AtomicUnitsPerQBTC || after.Height != 1 || after.LastBlockHash != block.Hash {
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
		Outputs:   []Output{f.bob.output(99 * AtomicUnitsPerQBTC)},
	}
	conflict := signed(t, conflictBody, f.genesis.Allocations, []testKey{f.alice}, SpendContext, false)
	if err := l.CheckTransaction(conflict); err != nil {
		t.Fatalf("conflicting spend must be valid before selecting the parent: %v", err)
	}
	prev := []Output{f.alice.output(89 * AtomicUnitsPerQBTC), f.bob.output(10 * AtomicUnitsPerQBTC)}
	body := Body{
		NetworkID: f.genesis.NetworkID,
		Inputs:    []Outpoint{{TxID: parentID, Index: 1}, {TxID: parentID, Index: 0}},
		Outputs:   []Output{f.bob.output(99 * AtomicUnitsPerQBTC)},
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
	if after.BurnedFees != AtomicUnitsPerQBTC || len(after.UTXOs) != 1 ||
		after.UTXOs[Outpoint{TxID: childID}] != body.Outputs[0] {
		t.Fatalf("unexpected post-state %+v", after)
	}
	if err := l.CheckTransaction(parent); !errors.Is(err, ErrInput) {
		t.Fatalf("rebroadcast of spent output: %v", err)
	}
}

func TestKeyedReadsReportInvalidRecords(t *testing.T) {
	f := newFixture()
	other := Outpoint{TxID: f.input.TxID, Index: 1}
	previous := f.alice.output(10 * AtomicUnitsPerQBTC)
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

func TestDeltaCommitPreservesV1(t *testing.T) {
	f := newFixture()
	coin := uint64(AtomicUnitsPerQBTC)
	funding := f.genesis.Allocations[0]
	for range 256 {
		f.genesis.Allocations = append(f.genesis.Allocations, f.bob.output(coin))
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
	intermediate, received, settled := f.alice.output(99*coin), f.bob.output(98*coin), f.alice.output(97*coin)
	parent, temporary := signSpend(f.input, funding, intermediate, f.alice)
	child, payment := signSpend(temporary, intermediate, received, f.alice)
	later, change := signSpend(payment, received, settled, f.bob)

	steps := []struct {
		transactions [][]byte
		spent        Outpoint
		created      Outpoint
		output       Output
		fee          uint64
	}{
		{[][]byte{parent, child}, f.input, payment, received, 2 * coin},
		{[][]byte{later}, payment, change, settled, coin},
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
		expected.BurnedFees += step.fee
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
		t.Logf("height %d: AppHash %x, transactions %d, burned fees %d",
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
				if err != nil || hash != info.AppHash || info.BurnedFees != 0 {
					t.Fatalf("repeated genesis: %x, error %v", hash, err)
				}
			}
			if tc.height == 1 {
				block := Block{Height: 1, Hash: Hash{1}, Transactions: [][]byte{f.transfer(t)}}
				replay, err := l.CommitBlock(block)
				if err != nil || replay.AppHash != info.AppHash || replay.TransactionCount != 1 ||
					snapshot(t, l).BurnedFees != AtomicUnitsPerQBTC {
					t.Fatalf("recovery replay %+v, error %v", replay, err)
				}
			}
		})
	}
}
