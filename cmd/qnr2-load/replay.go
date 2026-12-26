package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

type decision struct {
	Block  *types.Block
	Commit *types.Commit
}

type replay struct {
	grants            int
	sustainedSeconds  int
	offerRate         int
	doc               *types.GenesisDoc
	db                *qledger.Store
	prev              *types.Block
	results           []byte
	transfers, claims int
}

var mismatch = errors.New("QNR2 decision mismatch")

func (r *replay) check(d decision) (qledger.Block, error) {
	s, root := r.db.Tip()
	if d.Block == nil || d.Block.Height != s.Height()+1 || !bytes.Equal(d.Block.AppHash, root[:]) || !bytes.Equal(d.Block.LastResultsHash, r.results) {
		return qledger.Block{}, fmt.Errorf("%w at height %d: application or result commitment", mismatch, s.Height()+1)
	}
	return qledger.VerifyBlock(r.doc, r.prev, d.Block, d.Commit)
}

func (r *replay) apply(b qledger.Block, d decision) error {
	if _, err := r.db.Apply(b); err != nil {
		return err
	}
	results := make([]*abci.ExecTxResult, len(b.Transactions))
	for i, raw := range b.Transactions {
		results[i] = &abci.ExecTxResult{}
		if bytes.HasPrefix(raw, []byte("QRC2")) {
			r.claims++
		} else {
			r.transfers++
		}
	}
	r.results = sm.TxResultsHash(results)
	r.prev = d.Block
	return nil
}

func (r *replay) report(successor []byte) ([]byte, error) {
	if err := r.db.Audit(); err != nil {
		return nil, err
	}
	balances, err := r.db.Balances()
	if err != nil {
		return nil, err
	}
	s, root := r.db.Tip()
	t, c := s.Totals(), s.Counters()
	left, err := c.Outstanding(t)
	if err != nil {
		return nil, err
	}
	var slots [4]utxo.Amount
	for i, v := range s.Validators() {
		slots[i] = balances[v.Owner]
		delete(balances, v.Owner)
	}
	if len(balances) != 0 || !r.complete() {
		return nil, mismatch
	}
	report := map[string]any{
		"chain": r.doc.ChainID, "height": s.Height(), "app_hash": hex.EncodeToString(root[:]), "results_hash": hex.EncodeToString(r.results),
		"successor": hex.EncodeToString(successor), "live": s.Live(), "balances": slots, "gross": t.Gross, "burned": t.Burned, "issued": t.Issued,
		"subsidies": t.Rewards, "fees": c.Fees, "redeemed": c.Redeemed, "unclaimed": left, "transfers": r.transfers, "claims": r.claims,
	}
	if r.offerRate == highRate {
		stored, chain, err := r.db.JournalCheckpoint(s.Height())
		if err != nil {
			return nil, err
		}
		if stored != root {
			return nil, mismatch
		}
		report["journal_chain"] = hex.EncodeToString(chain[:])
	}
	return json.Marshal(report)
}

func save(name string, v any) error {
	data, err := cmtjson.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(name, data, 0600)
}
func load(name string, v any) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	return cmtjson.Unmarshal(data, v)
}

// Bound the inputs before reading a manifest or doing any expensive replay.
// The archive itself stays on disk and the scanner bounds each decision.
func checkPinnedFiles(dir string, lanes int) error {
	limits := map[string]int64{
		"manifest.bin": 44 + 4*1992 + 4 + int64(lanes)*57,
		"blocks.jsonl": 12 << 30,
		"report.json":  1 << 20,
	}
	for i := range 5 {
		limits[fmt.Sprintf("node%d.json", i)] = 16 << 20
	}
	for name, limit := range limits {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
			return fmt.Errorf("%w: invalid pinned evidence size for %s", mismatch, name)
		}
	}
	return nil
}

func (r *replay) verify(dir string) ([]byte, error) {
	f, err := os.Open(filepath.Join(dir, "blocks.jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 128<<10), 16<<20)
	for sc.Scan() {
		var d decision
		if err := cmtjson.Unmarshal(sc.Bytes(), &d); err != nil {
			return nil, err
		}
		b, err := r.check(d)
		if err != nil {
			return nil, err
		}
		if err = r.apply(b, d); err != nil {
			return nil, err
		}
	}
	if err = sc.Err(); err != nil {
		return nil, err
	}
	var hash []byte
	for i := 0; i < 5; i++ {
		var d decision
		if err = load(filepath.Join(dir, fmt.Sprintf("node%d.json", i)), &d); err != nil {
			return nil, err
		}
		if _, err = r.check(d); err != nil {
			return nil, err
		}
		if len(d.Block.Txs) != 0 {
			return nil, mismatch
		}
		if i > 0 && !bytes.Equal(hash, d.Block.Hash()) {
			return nil, mismatch
		}
		hash = d.Block.Hash()
	}
	return r.report(hash)
}

// Only the live sustained driver can opt in. A verifier always reconstructs
// the signed execution on an independent disk-backed index.
func openReplay(mode, path string, manifest []byte) (*qledger.Store, error) {
	resident := mode == "sustain-resident"
	create := qledger.Open
	if resident {
		create = qledger.CreateResident
	}
	db, err := create(path, manifest)
	if err != nil {
		return nil, err
	}
	if db.ResidentIndex() != resident || db.PackedJournal() || db.HeightJournal() {
		return nil, errors.Join(mismatch, db.Close())
	}
	return db, nil
}

// Derive the exact mode from the reopened store. A per-height journal
// also contains packed rows, but cannot satisfy a flat packed request.
func replicaMode(db *qledger.Store) string {
	mode := "replica"
	if db.ResidentIndex() {
		mode += "-resident"
	}
	if db.PackedJournal() {
		mode += "-packed"
	}
	if db.HeightJournal() {
		mode += "-height"
	}
	return mode
}

func run(args []string) error {
	if len(args) < 2 {
		return errors.New("expected mode and evidence directory")
	}
	mode, dir := args[0], args[1]
	if mode == "history" || mode == "observer-history" {
		if len(args) != 2 {
			return mismatch
		}
		return history(dir, mode == "observer-history", os.Stdout)
	}
	if mode == "status" {
		return status(dir)
	}
	if mode == "verify-sustain" && len(args) > 2 && (args[2] == "7200" || len(args) > 3) {
		lanes := sustainedLanes
		if args[2] != "7200" {
			lanes = highLanes
		}
		if err := checkPinnedFiles(dir, lanes); err != nil {
			return err
		}
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.bin"))
	if err != nil {
		return err
	}
	grants, err := qledger.GrantCount(manifest)
	if err != nil {
		return err
	}
	r := &replay{grants: grants}
	switch mode {
	case "verify-sustain":
		if !r.selectVerification(args[2:], manifest) {
			return fmt.Errorf("%w: check the duration, target and required manifest pin", mismatch)
		}
	case "sustain", "sustain-resident":
		if len(args) < 5 || !r.selectSustained(args[4], args[5:]...) {
			return mismatch
		}
	}
	doc, err := qledger.EngineGenesis(manifest)
	if err != nil {
		return err
	}
	switch profile, ordered := strings.CutSuffix(mode, "-ordered"); profile {
	case "replica", "replica-resident", "replica-packed", "replica-resident-packed", "replica-resident-packed-height":
		if len(args) != 3 && !(mode == "replica" && len(args) == 4) {
			return mismatch
		}
		report, err := readCheckpoint(dir, ordered)
		if err != nil {
			return err
		}
		var pin utxo.Hash
		if len(args) == 4 {
			raw, decodeErr := hex.DecodeString(args[3])
			if decodeErr != nil || len(raw) != 32 || hex.EncodeToString(raw) != args[3] {
				return mismatch
			}
			pin = utxo.Hash(raw)
			if pin == (utxo.Hash{}) {
				return mismatch
			}
		}
		db, err := qledger.OpenReplica(args[2], manifest, pin)
		if err != nil {
			return err
		}
		defer db.Close()
		if replicaMode(db) != profile {
			return fmt.Errorf("%w: unexpected replica storage profile", mismatch)
		}
		return report.check(db, os.Stdout)
	}
	temp, err := os.MkdirTemp("", "qnr2-load-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	db, err := openReplay(mode, filepath.Join(temp, "state.db"), manifest)
	if err != nil {
		return err
	}
	defer db.Close()
	r.doc, r.db, r.results = doc, db, sm.TxResultsHash(nil)
	var data []byte
	switch mode {
	case "verify-sustain":
		data, err = r.verify(dir)
	case "sustain", "sustain-resident":
		data, err = r.measure(dir, args[2], args[3], r.offerRate, r.sustainedSeconds)
	case "verify":
		data, err = r.verify(dir)
	case "bench":
		data, err = r.bench(dir, args[2:])
	case "live", "soak", "retention":
		data, err = r.live(dir, args[2:], mode)
	default:
		return errors.New("unknown mode")
	}
	if err != nil {
		return err
	}
	if mode == "retention" || mode == "soak" || mode == "live" || mode == "bench" || mode == "sustain" || mode == "sustain-resident" {
		if err = os.WriteFile(filepath.Join(dir, "report.json"), data, 0600); err != nil {
			return err
		}
	} else {
		expected, err := os.ReadFile(filepath.Join(dir, "report.json"))
		if err != nil || !bytes.Equal(data, expected) {
			return mismatch
		}
	}
	fmt.Printf("manifest_sha256=%x\n%s\n", sha256.Sum256(manifest), data)
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
