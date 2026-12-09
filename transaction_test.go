package utxo

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
)

func TestTransactionRejections(t *testing.T) {
	f := newFixture()
	l := openInitialized(t, filepath.Join(t.TempDir(), "ledger.db"), f.genesis)
	raw := f.transfer(t)
	tx, err := DecodeTransaction(raw)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := EncodeTransaction(tx)
	if err != nil || !bytes.Equal(roundTrip, raw) {
		t.Fatalf("encoding round trip: %v", err)
	}
	const outputCountOffset, outputOffset, bodyLength = 72, 74, 172
	mutate := func(offset int, value byte) []byte {
		mutated := bytes.Clone(raw)
		mutated[offset] = value
		return mutated
	}
	amount := func(value Amount) []byte {
		mutated := bytes.Clone(raw)
		copy(mutated[outputOffset:], value.appendLE(nil))
		return mutated
	}
	wrongReference := append([]Output(nil), f.genesis.Allocations...)
	wrongReference[0].Amount.hi ^= 1
	duplicateBody := tx.Body
	duplicateBody.Inputs = []Outpoint{f.input, f.input}
	conflictingBody := tx.Body
	conflictingBody.Outputs = []Output{f.bob.output(testCoins(99))}
	conflict := signed(t, conflictingBody, f.genesis.Allocations, []testKey{f.alice}, SpendContext, false)

	before := snapshot(t, l)
	for _, tc := range []struct {
		name string
		raw  []byte
		err  error
	}{
		{"wire v1 marker", mutate(0, 1), ErrEncoding},
		{"zero inputs", mutate(34, 0), ErrEncoding},
		{"too many inputs", mutate(34, 17), ErrEncoding},
		{"zero outputs", mutate(outputCountOffset, 0), ErrEncoding},
		{"too many outputs", mutate(outputCountOffset, 17), ErrEncoding},
		{"truncated input", raw[:70], ErrEncoding},
		{"truncated output", raw[:bodyLength-1], ErrEncoding},
		{"truncated public key", raw[:bodyLength+len(tx.Witnesses[0].PublicKey)-1], ErrEncoding},
		{"truncated signature", raw[:len(raw)-1], ErrEncoding},
		{"trailing bytes", append(bytes.Clone(raw), 0), ErrEncoding},
		{"oversized transaction", make([]byte, MaxTransactionBytes+1), ErrEncoding},
		{"unknown condition", mutate(outputOffset+16, 2), ErrEncoding},
		{"wrong network", mutate(2, 0xff), ErrNetwork},
		{"wrong input outpoint", mutate(36, raw[36]^1), ErrInput},
		{"wrong output owner", mutate(outputOffset+17, raw[outputOffset+17]^1), ErrAuthorization},
		{"changed output amount", mutate(outputOffset+outputSize+8, raw[outputOffset+outputSize+8]^4), ErrAuthorization},
		{"zero amount", amount(Amount{}), ErrAmount},
		{"overspend", amount(testCoins(100)), ErrAmount},
		{"output addition overflow", amount(MaxAmount()), ErrAmount},
		{"output outside range", amount(Amount{lo: MaxAmount().lo + 1, hi: MaxAmount().hi}), ErrAmount},
		{"wrong public key bytes", mutate(bodyLength, raw[bodyLength]^1), ErrAuthorization},
		{"wrong signature bytes", mutate(len(raw)-1, raw[len(raw)-1]^1), ErrAuthorization},
		{"wrong signing key", signed(t, tx.Body, f.genesis.Allocations, []testKey{f.bob}, SpendContext, false), ErrAuthorization},
		{"wrong signature context", signed(t, tx.Body, f.genesis.Allocations, []testKey{f.alice}, "wrong", false), ErrAuthorization},
		{"wrong referenced amount", signed(t, tx.Body, wrongReference, []testKey{f.alice}, SpendContext, false), ErrAuthorization},
		{"duplicate input", signed(t, duplicateBody, []Output{f.genesis.Allocations[0], f.genesis.Allocations[0]}, []testKey{f.alice, f.alice}, SpendContext, false), ErrInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := l.CheckTransaction(tc.raw); !errors.Is(err, tc.err) {
				t.Fatalf("CheckTransaction got %v, want %v", err, tc.err)
			}
			if _, err := l.CommitBlock(Block{Height: 1, Transactions: [][]byte{tc.raw}}); !errors.Is(err, tc.err) {
				t.Fatalf("CommitBlock got %v, want %v", err, tc.err)
			}
			assertUnchanged(t, l, before)
		})
	}

	if _, err := l.CommitBlock(Block{Height: 1, Transactions: [][]byte{raw, conflict}}); !errors.Is(err, ErrInput) {
		t.Fatalf("conflicting spend: %v", err)
	}
	assertUnchanged(t, l, before)
}

func TestBlockLimits(t *testing.T) {
	f := newFixture()
	f.genesis.Allocations = make([]Output, MaxBlockInputs+1)
	for index := range f.genesis.Allocations {
		f.genesis.Allocations[index] = f.alice.output(AmountFromUint64(1))
	}
	l := openInitialized(t, filepath.Join(t.TempDir(), "ledger.db"), f.genesis)
	before := snapshot(t, l)
	var transactions [][]byte
	for first := 0; first < len(f.genesis.Allocations); first += MaxInputs {
		count := min(MaxInputs, len(f.genesis.Allocations)-first)
		body := Body{
			NetworkID: f.genesis.NetworkID,
			Inputs:    make([]Outpoint, count),
			Outputs:   []Output{f.bob.output(AmountFromUint64(uint64(count)))},
		}
		signers := make([]testKey, count)
		for index := range body.Inputs {
			body.Inputs[index] = Outpoint{TxID: f.input.TxID, Index: uint32(first + index)}
			signers[index] = f.alice
		}
		transactions = append(transactions, signed(t, body, f.genesis.Allocations[first:first+count], signers, SpendContext, false))
	}
	if _, err := l.ValidateProposal(1, transactions); !errors.Is(err, ErrBlockLimit) {
		t.Fatalf("authorization limit: %v", err)
	}
	if _, err := l.CommitBlock(Block{Height: 1, Transactions: transactions}); !errors.Is(err, ErrBlockLimit) {
		t.Fatalf("commit above authorization limit: %v", err)
	}
	oversized := [][]byte{make([]byte, MaxBlockTxBytes), {1}}
	if _, err := l.ValidateProposal(1, oversized); !errors.Is(err, ErrBlockLimit) {
		t.Fatalf("raw byte limit: %v", err)
	}
	assertUnchanged(t, l, before)

	selected, err := l.PrepareProposal(transactions, MaxBlockTxBytes)
	if err != nil || len(selected) != MaxBlockInputs/MaxInputs {
		t.Fatalf("selected %d transactions, error %v", len(selected), err)
	}
	if _, err := l.CommitBlock(Block{Height: 1, Transactions: selected}); err != nil {
		t.Fatal(err)
	}
	after := snapshot(t, l)
	if !after.BurnedFees.IsZero() || after.GenesisSupply != AmountFromUint64(MaxBlockInputs+1) ||
		len(after.UTXOs) != len(selected)+1 {
		t.Fatalf("unexpected state at exact budget: %+v", after)
	}
}

func TestGenesisGuards(t *testing.T) {
	f := newFixture()
	path := filepath.Join(t.TempDir(), "ledger.db")
	l, err := Open(path, f.genesis)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := l.Info(); err != nil || info.Initialized || info.Height != 0 || info.AppHash != (Hash{}) {
		t.Fatalf("uninitialized info %+v, error %v", info, err)
	}
	if _, err := l.CommitBlock(Block{Height: 1}); !errors.Is(err, ErrUninitialized) {
		t.Fatalf("commit before initialization: %v", err)
	}
	if _, err := l.InitChain(f.genesis); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, l)
	differentAmount := Genesis{NetworkID: f.genesis.NetworkID, Allocations: []Output{f.alice.output(AmountFromUint64(101))}}
	differentNetwork := Genesis{NetworkID: Hash{1}, Allocations: f.genesis.Allocations}
	for _, invalid := range []Genesis{
		{NetworkID: f.genesis.NetworkID},
		{NetworkID: f.genesis.NetworkID, Allocations: []Output{f.alice.output(AmountFromUint64(0))}},
		{NetworkID: f.genesis.NetworkID, Allocations: []Output{f.alice.output(MaxAmount()), f.bob.output(AmountFromUint64(1))}},
		differentAmount,
		differentNetwork,
	} {
		if _, err := l.InitChain(invalid); !errors.Is(err, ErrGenesis) {
			t.Fatalf("inconsistent genesis: %v", err)
		}
		assertUnchanged(t, l, before)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []Genesis{differentAmount, differentNetwork} {
		if _, err := Open(path, changed); !errors.Is(err, ErrGenesis) {
			t.Fatalf("reopen with inconsistent genesis: %v", err)
		}
	}
}

func TestStateHashNumericIndexOrder(t *testing.T) {
	id := Hash{0x44}
	a := Outpoint{TxID: id, Index: 1}
	b := Outpoint{TxID: id, Index: 256}
	first := Output{Amount: AmountFromUint64(2), ConditionType: ConditionMLDSA65, OwnerID: Hash{0x99}}
	second := Output{Amount: AmountFromUint64(3), ConditionType: ConditionMLDSA65, OwnerID: Hash{0xaa}}
	state := State{NetworkID: Hash{1}, Height: 2, BurnedFees: AmountFromUint64(1)}
	assertHex(t, stateHash(state, map[Outpoint]Output{a: first, b: second}), "f08dd9d9e0f8ae02c08854570f0187fc4ef1e7e383e36aa45d8af6b26abb2131")
	assertHex(t, stateHash(state, map[Outpoint]Output{b: second, a: first}), "f08dd9d9e0f8ae02c08854570f0187fc4ef1e7e383e36aa45d8af6b26abb2131")
}

func TestWitnessBindsInputPosition(t *testing.T) {
	f := newFixture()
	unit := f.alice.output(AmountFromUint64(5))
	f.genesis.Allocations = []Output{unit, unit}
	l := openInitialized(t, filepath.Join(t.TempDir(), "ledger.db"), f.genesis)
	body := Body{
		NetworkID: f.genesis.NetworkID,
		Inputs:    []Outpoint{f.input, {TxID: f.input.TxID, Index: 1}},
		Outputs:   []Output{f.bob.output(AmountFromUint64(10))},
	}
	raw := signed(t, body, f.genesis.Allocations, []testKey{f.alice, f.alice}, SpendContext, false)
	if err := l.CheckTransaction(raw); err != nil {
		t.Fatal(err)
	}
	tx, err := DecodeTransaction(raw)
	if err != nil {
		t.Fatal(err)
	}
	// Both referenced outputs have identical bytes. Copying the witness can
	// change validation only through the signed input position.
	tx.Witnesses[1] = tx.Witnesses[0]
	bad, err := EncodeTransaction(tx)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, l)
	if err := l.CheckTransaction(bad); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("copied witness accepted for a different input position: %v", err)
	}
	if _, err := l.CommitBlock(Block{Height: 1, Transactions: [][]byte{bad}}); !errors.Is(err, ErrAuthorization) {
		t.Fatalf("copied witness block result: %v", err)
	}
	assertUnchanged(t, l, before)
}
