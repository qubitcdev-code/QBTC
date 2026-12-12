package assetlab

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"testing"

	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func TestCorruptCheckpointRejected(t *testing.T) {
	path, network, allocations, block := storeFixture(t)
	s := openStoreFixture(t, path, network, allocations)
	if _, err := s.InitChain(network, allocations); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalize(block); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); err != nil {
		t.Fatal(err)
	}
	raw := encodeCheckpoint(s.origin, s.durable)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var header diskHeader
	n, err := binary.Decode(raw, binary.LittleEndian, &header)
	if err != nil {
		t.Fatal(err)
	}

	// Recompute the outer checksum so these cases also test the inner
	// commitment, framing and supply checks on the actual reopen path.
	for name, edit := range map[string]func(*diskHeader, []byte){
		"schema":                 func(h *diskHeader, _ []byte) { h.Schema = 2 },
		"partial initialization": func(h *diskHeader, _ []byte) { h.Initialized = 0 },
		"native supply":          func(h *diskHeader, _ []byte) { h.Supply[0]++ },
		"count":                  func(h *diskHeader, _ []byte) { h.Count = 0 },
		"app hash":               func(h *diskHeader, _ []byte) { h.AppHash[0]++ },
		"registry size":          func(_ *diskHeader, b []byte) { binary.LittleEndian.PutUint32(b[56:], ^uint32(0)) },
		"burned":                 func(h *diskHeader, b []byte) { b[40]++; h.AppHash = hash("state", b) },
		"asset supply":           func(h *diskHeader, b []byte) { b[60+32]++; h.AppHash = hash("state", b) },
		"asset order": func(h *diskHeader, b []byte) {
			a, z := b[60:108], b[108:156]
			for i := range a {
				a[i], z[i] = z[i], a[i]
			}
			h.AppHash = hash("state", b)
		},
		"output size": func(_ *diskHeader, b []byte) { binary.LittleEndian.PutUint32(b[156:], ^uint32(0)) },
		"checksum":    func(_ *diskHeader, _ []byte) {},
	} {
		t.Run(name, func(t *testing.T) {
			h := header
			state := append([]byte(nil), raw[n:len(raw)-32]...)
			edit(&h, state)
			payload, err := binary.Append(nil, binary.LittleEndian, h)
			if err != nil {
				t.Fatal(err)
			}
			payload = append(payload, state...)
			sum := hash("checkpoint", payload)
			if name == "checksum" {
				sum[0]++
			}
			db, err := bolt.Open(path, 0600, nil)
			if err != nil {
				t.Fatal(err)
			}
			err = db.Update(func(tx *bolt.Tx) error { return tx.Bucket(storeBucket).Put(recordKey, append(payload, sum[:]...)) })
			if closeErr := db.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if err != nil {
				t.Fatal(err)
			}
			requireRejectedOpen(t, path, network, allocations)
		})
	}
}

func TestStoreCommitFailureRequiresReopen(t *testing.T) {
	path, network, allocations, block := storeFixture(t)
	s := openStoreFixture(t, path, network, allocations)
	if _, err := s.InitChain(network, allocations); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Finalize(block); err != nil {
		t.Fatal(err)
	}
	// Simulate loss of the database handle between execution and persistence.
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal("expected uncertain commit", err)
	}
	if _, err := s.Info(); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal("unexpected durable status", err)
	}
	if _, err := s.Snapshot(); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal("unexpected snapshot", err)
	}
	if _, err := s.Finalize(block); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal("unexpected replay", err)
	}
	recovered := openStoreFixture(t, path, network, allocations)
	defer recovered.Close()
	state, err := New(network, allocations)
	if err != nil {
		t.Fatal(err)
	}
	requireStored(t, recovered, state, utxo.Block{})
}

func TestOrdinaryLedgerRejectsLabStore(t *testing.T) {
	path, network, allocations, block := storeFixture(t)
	for phase := range 3 {
		s := openStoreFixture(t, path, network, allocations)
		switch phase {
		case 1:
			if _, err := s.InitChain(network, allocations); err != nil {
				t.Fatal(err)
			}
		case 2:
			if _, err := s.Finalize(block); err != nil {
				t.Fatal(err)
			}
			if err := s.Commit(); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if ordinary, err := utxo.Open(path, utxo.Genesis{NetworkID: network, Allocations: allocations}); err == nil {
			ordinary.Close()
			t.Fatalf("v2 adopted lab database at phase %d", phase)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("v2 changed lab database at phase %d: %v", phase, err)
		}
	}
	s := openStoreFixture(t, path, network, allocations)
	defer s.Close()
	info, err := s.Info()
	if err != nil || info.Height != 1 {
		t.Fatalf("unexpected recovered info %+v: %v", info, err)
	}
}
