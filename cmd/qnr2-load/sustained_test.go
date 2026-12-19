package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func TestSustainedProfiles(t *testing.T) {
	for _, tc := range []struct {
		grants  int
		seconds string
		count   int
	}{
		{1023, "30", 0}, {1024, "5", 0}, {1024, "30s", 0}, {1024, "3000", 0},
		{1024, "30", 3300}, {1024, "300", 33000}, {1024, "1800", 198000},
		{2048, "1800", 0}, {1024, "1800s", 0}, {1024, "01800", 0},
		{1024, "7200", 792000}, {2048, "7200", 0},
		{1024, "07200", 0}, {1024, "7200s", 0}, {1024, "7201", 0},
	} {
		r := replay{grants: tc.grants}
		if r.selectSustained(tc.seconds) != (tc.count > 0) {
			t.Fatalf("unexpected profile %+v", tc)
		}
		if tc.count == 0 {
			continue
		}
		for _, count := range []int{0, 1024, 3300, 33000, 198000, 792000, tc.count - 1, tc.count + 1} {
			r.transfers = count
			if r.complete() != (tc.count == count) {
				t.Fatal("wrong transfer requirement", tc, count)
			}
		}
		r.transfers, r.claims = tc.count, 1
		if r.complete() {
			t.Fatal("unexpected claim accepted")
		}
	}
	if r := (replay{grants: 1024, transfers: 33000}); r.complete() {
		t.Fatal("ordinary verifier accepted sustained delivery")
	}
}

func TestSustainedVerificationPin(t *testing.T) {
	manifest := []byte("external pin fixture")
	h := sha256.Sum256(manifest)
	pin := hex.EncodeToString(h[:])
	for _, args := range [][]string{{"30"}, {"300"}, {"1800"}, {"7200", pin}} {
		r := replay{grants: sustainedLanes}
		if !r.selectVerification(args, manifest) {
			t.Fatalf("wrong profile %v", args)
		}
	}
	for _, args := range [][]string{nil, {"7200"}, {"7200", ""}, {"7200", strings.ToUpper(pin)},
		{"7200", pin + "0"}, {"7200", pin, pin}, {"1800", pin}, {"300", pin}, {"30", pin}} {
		r := replay{grants: sustainedLanes}
		if r.selectVerification(args, manifest) {
			t.Fatalf("accepted %v", args)
		}
	}
	r := replay{grants: sustainedLanes}
	if r.selectVerification([]string{"7200", pin}, append(manifest, 0)) {
		t.Fatal("accepted a changed manifest")
	}
}

func TestTwoHourEvidenceLimits(t *testing.T) {
	dir := t.TempDir()
	files := []string{"manifest.bin", "blocks.jsonl", "report.json",
		"node0.json", "node1.json", "node2.json", "node3.json", "node4.json"}
	for _, name := range files {
		if checkTwoHourFiles(dir) == nil {
			t.Fatal("accepted incomplete evidence")
		}
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0600))
	}
	must(t, checkTwoHourFiles(dir))
	report := filepath.Join(dir, "report.json")
	must(t, os.Truncate(report, 1<<20))
	must(t, checkTwoHourFiles(dir))
	must(t, os.Truncate(report, 1<<20+1))
	if checkTwoHourFiles(dir) == nil {
		t.Fatal("accepted oversized report")
	}
	must(t, os.Truncate(report, 1))
	must(t, os.Truncate(filepath.Join(dir, "blocks.jsonl"), 0))
	if checkTwoHourFiles(dir) == nil {
		t.Fatal("accepted empty archive")
	}
}

func TestLaneMissStopsOffer(t *testing.T) {
	rows := make([]receipt, 1)
	err := offer(t.Context(), nil, time.Now(), sustainedRate, []chan []byte{make(chan []byte, 1)}, rows)
	if err == nil || rows[0] != (receipt{}) {
		t.Fatal("missing lane changed the schedule")
	}
}

func TestSustainedRotation(t *testing.T) {
	// Three representative lanes span all initial recipients. Exercise
	// every generation reached in the two-hour profile, including
	// the last partial round, with exact previous-output heights.
	raw, err := os.ReadFile("../../docs/protocol/testdata/native-v1/vectors.json")
	must(t, err)
	var v struct{ Manifest string }
	must(t, json.Unmarshal(raw, &v))
	m, err := hex.DecodeString(v.Manifest)
	must(t, err)
	copy(m, "QNR2")
	const size = mldsa65.PublicKeySize + 8 + 32
	var w workload
	var owners [4]utxo.Hash
	for i := range owners {
		pk, key := mldsa65.NewKeyFromSeed(&[32]byte{byte(i + 13)})
		w.keys[i] = key
		owners[i] = utxo.OwnerID([mldsa65.PublicKeySize]byte(pk.Bytes()))
		copy(m[44+(i+1)*size-32:], owners[i][:])
	}
	const share = uint64(1_000_000)
	le := binary.LittleEndian
	m = le.AppendUint32(m[:44+4*size], 3)
	for range 3 {
		m = le.AppendUint64(append(m, byte(issuance.Mining)), share)
		m = le.AppendUint64(m, 0)
		m = le.AppendUint64(append(m, owners[0][:]...), 1)
	}
	db, err := qledger.Open(filepath.Join(t.TempDir(), "ledger.db"), m)
	must(t, err)
	defer db.Close()
	s, _ := db.Tip()
	start := time.Unix(int64(le.Uint64(m[36:])), 0).UTC()
	apply := func(h int64, txs [][]byte) {
		b := qledger.Block{Height: h, Hash: utxo.Hash{byte(h), byte(h >> 8)}, Time: start.Add(time.Duration(h-1) * time.Second), Transactions: txs}
		if h > 1 {
			for _, val := range s.Validators() {
				b.Votes = append(b.Votes, issuance.Vote{Address: val.Address, Power: val.Power, Flag: types.BlockIDFlagCommit})
			}
		}
		_, err := db.Apply(b)
		must(t, err)
	}
	txs, rows, err := w.presign(db, 3)
	must(t, err)
	if _, _, err = w.follow(db, txs[0], sustainedLanes); err == nil {
		t.Fatal("signed uncommitted predecessor")
	}
	remaining := [3]uint64{share, share, share}
	const generations = (792000 + sustainedLanes - 1) / sustainedLanes
	for generation := range generations {
		h := int64(generation*2 + 1)
		apply(h, txs)
		apply(h+1, nil)
		for i, parent := range txs {
			index := generation*sustainedLanes + i
			fee := uint64(8) << (index % 3)
			remaining[i] -= fee
			tx, err := utxo.DecodeTransaction(parent[4:])
			must(t, err)
			if rows[i].Index != index || rows[i].Hash != hex.EncodeToString(txHash(parent)) || rows[i].Fee != fee ||
				tx.Outputs[0].OwnerID != owners[(1+i+generation)%4] || tx.Outputs[0].Amount != utxo.AmountFromUint64(remaining[i]) {
				t.Fatalf("bad transfer %d", index)
			}
			if generation+1 < generations {
				txs[i], rows[i], err = w.follow(db, parent, index+sustainedLanes)
				must(t, err)
			}
		}
	}
	must(t, db.Audit())
}
