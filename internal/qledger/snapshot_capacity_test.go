package qledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestSnapshotVersionAndPublication(t *testing.T) {
	_, file, pin := snapshotFixture(t)
	// Digest of this signed fixture from the original version 1 writer.
	if fmt.Sprintf("%x", pin) != "53e0c28e06f4b9c5a9aa24c680f04038f71975929df1f804767668447f89d8dc" {
		t.Fatal("legacy snapshot bytes changed")
	}
	original, err := os.ReadFile(file)
	appMust(t, err)
	genesis, _ := appProfile(t)
	for _, version := range []byte{'0', '2', '3'} {
		raw := bytes.Clone(original)
		raw[len("QNR2/SNAPSHOT/")] = version
		appMust(t, os.WriteFile(file, raw, 0600))
		// A valid digest of a noncanonical representation is insufficient.
		if err := RestoreSnapshot(file+".db", genesis, file, sha256.Sum256(raw)); !errors.Is(err, errSnapshot) {
			t.Fatal("unexpected version result", version, err)
		}
		if _, err := os.Lstat(file + ".db"); !os.IsNotExist(err) {
			t.Fatal("published a rejected version")
		}
	}
}

// Use the independent wire widths to exercise framing in ordinary CI.
// The tagged scale tests also rebuild and verify signed trees at these sizes.
func TestSnapshotIDCapacity(t *testing.T) {
	const limit = 262_144
	if snapshotVersion(limit) != "QNR2/SNAPSHOT/1\x00" || snapshotVersion(limit+1) != "QNR2/SNAPSHOT/2\x00" {
		t.Fatal("wrong version threshold")
	}
	data := make([]byte, 4+421+limit*34)
	data[4] = 'H'
	ids := data[4+421:]
	for i := range limit {
		record := ids[i*34:]
		record[0], record[33] = 'I', 1
		binary.BigEndian.PutUint32(record[29:], uint32(i))
	}
	seen := 0
	visit := func(_, _ []byte) error { seen++; return nil }
	for _, count := range []uint32{limit, limit + 1} {
		seen = 0
		le.PutUint32(data, count)
		appMust(t, walkSnapshot(data[:4+421+(count-1)*34], visit))
		if seen != int(count) {
			t.Fatal("skipped a record", seen)
		}
	}
	for _, n := range []uint32{0, uint32((len(data)-4)/34 + 1), ^uint32(0)} {
		seen = 0
		le.PutUint32(data, n)
		if err := walkSnapshot(data, visit); err == nil || seen != 0 {
			t.Fatal("visited records with impossible count", n)
		}
	}
	le.PutUint32(data, limit+1)
	for _, raw := range [][]byte{data[:len(data)-1], data[:len(data)-34]} {
		if err := walkSnapshot(raw, visit); err == nil {
			t.Fatal("accepted missing ID bytes")
		}
	}
	// Duplicate the last ID and then a key across the 4,096-record batch
	// boundary. The header is the first record.
	for _, i := range []int{limit - 1, 4095} {
		binary.BigEndian.PutUint32(ids[i*34+29:], uint32(i-1))
		if err := walkSnapshot(data, visit); err == nil {
			t.Fatal("accepted duplicate ID", i)
		}
		binary.BigEndian.PutUint32(ids[i*34+29:], uint32(i))
	}
	// Keep all IDs distinct but reverse the adjacent keys across batches.
	binary.BigEndian.PutUint32(ids[4094*34+29:], 4095)
	binary.BigEndian.PutUint32(ids[4095*34+29:], 4094)
	if err := walkSnapshot(data, visit); err == nil {
		t.Fatal("accepted out-of-order IDs")
	}
	binary.BigEndian.PutUint32(ids[4094*34+29:], 4094)
	binary.BigEndian.PutUint32(ids[4095*34+29:], 4095)
	noHeader := data[421:]
	le.PutUint32(noHeader, limit)
	if err := walkSnapshot(noHeader, visit); err == nil {
		t.Fatal("accepted IDs without the monetary header")
	}
}

func TestSnapshotByteCeilingBeforeVisit(t *testing.T) {
	raw := make([]byte, (32<<20)+1)
	le.PutUint32(raw, 1)
	raw[4] = 'H'
	visited := false
	err := walkSnapshot(raw, func(_, _ []byte) error {
		visited = true
		return nil
	})
	if err == nil || visited {
		t.Fatal("oversized record buffer reached visitor")
	}
}

func TestSnapshotLiveCoinBudget(t *testing.T) {
	const coins = 262_143
	data := make([]byte, 4+(coins+1)*94+421+34)
	for i := range coins + 1 {
		k := data[4+i*94:]
		k[0] = 'C'
		binary.BigEndian.PutUint32(k[29:], uint32(i))
	}
	suffix := data[4+(coins+1)*94:]
	suffix[0], suffix[421], suffix[454] = 'H', 'I', 1
	seen := 0
	visit := func(k, _ []byte) error {
		if k[0] == 'C' {
			seen++
		}
		return nil
	}
	le.PutUint32(data, coins+3)
	if err := walkSnapshot(data, visit); !errors.Is(err, errSnapshotCapacity) || seen != coins {
		t.Fatal("excess coin reached visitor", seen, err)
	}
	// Drop the first coin. One extra ID is allowed beyond the v1 limit.
	seen = 0
	data = data[94:]
	le.PutUint32(data, coins+2)
	appMust(t, walkSnapshot(data, visit))
	if seen != coins {
		t.Fatal("live coin budget changed", seen)
	}
}
