package qledger

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

func snapshotFixture(t *testing.T) (walletFixture, string, utxo.Hash) {
	t.Helper()
	f := makeWallet(t)
	path := filepath.Join(t.TempDir(), "snapshot.bin")
	pin, err := f.app.ExportSnapshot(path, f.signed(t, f.successor, types.BlockIDFlagCommit))
	appMust(t, err)
	return f, path, pin
}

func openRestored(t *testing.T, db string, pin utxo.Hash) *Application {
	t.Helper()
	raw, _ := appProfile(t)
	a, err := OpenSnapshotApplication(db, raw, pin)
	appMust(t, err)
	t.Cleanup(func() { a.Close() })
	return a
}

func signedRequest(t *testing.T, a *Application, b *types.Block) *abci.RequestFinalizeBlock {
	t.Helper()
	chain, err := proofChain(a.doc)
	appMust(t, err)
	return &abci.RequestFinalizeBlock{
		Hash: b.Hash(), Height: b.Height, Time: b.Time, Txs: b.Txs.ToSliceOfBytes(),
		NextValidatorsHash: b.NextValidatorsHash, ProposerAddress: b.ProposerAddress,
		DecidedLastCommit: sm.BuildLastCommitInfo(b, chain.Validators, a.doc.InitialHeight),
	}
}

// Build each successor from an authenticated parent, using exactly the
// results recorded by the full-history application.
func snapshotNext(t *testing.T, a *Application, prev *types.Block, txs ...types.Tx) *types.Block {
	t.Helper()
	chain, err := proofChain(a.doc)
	appMust(t, err)
	result, err := a.CheckDecision(signedRequest(t, a, prev))
	appMust(t, err)
	last := proofCommit(t, a.doc, prev, types.BlockIDFlagCommit)
	chain.Version.Consensus.App = AppVersion
	chain.LastBlockID, chain.LastBlockHeight, chain.LastBlockTime = last.BlockID, prev.Height, prev.Time
	chain.LastValidators = chain.Validators
	chain.AppHash, chain.LastResultsHash = result.AppHash, sm.TxResultsHash(result.TxResults)
	b, err := chain.MakeBlock(prev.Height+1, txs, last, nil, a.doc.Validators[0].Address)
	appMust(t, err)
	_, err = VerifyBlock(a.doc, prev, b, proofCommit(t, a.doc, b, types.BlockIDFlagCommit))
	appMust(t, err)
	return b
}

func matchApplications(t *testing.T, full, restored *Application) {
	t.Helper()
	left, l := full.Store().Tip()
	right, r := restored.Store().Tip()
	if l != r || !bytes.Equal(left.header(), right.header()) ||
		full.GenesisRoot() != restored.GenesisRoot() || !bytes.Equal(full.store.tip.row, restored.store.tip.row) {
		t.Fatal("checkpoint or journal diverged")
	}
	want, err := full.Store().Balances()
	appMust(t, err)
	got, err := restored.Store().Balances()
	appMust(t, err)
	if !reflect.DeepEqual(want, got) {
		t.Fatal("balances diverged")
	}
	appMust(t, restored.Store().Audit())
}

func applyBoth(t *testing.T, full, restored *Application, b *types.Block) {
	t.Helper()
	ctx := t.Context()
	req := signedRequest(t, full, b)
	want, err := full.FinalizeBlock(ctx, req)
	appMust(t, err)
	got, err := restored.FinalizeBlock(ctx, req)
	appMust(t, err)
	if !reflect.DeepEqual(want, got) {
		t.Fatal("different ABCI results")
	}
	for _, a := range []*Application{full, restored} {
		_, err = a.Commit(ctx, nil)
		appMust(t, err)
	}
	matchApplications(t, full, restored)
}

func TestSnapshotReplayAndRenewal(t *testing.T) {
	ctx := t.Context()
	f, file, pin := snapshotFixture(t)
	m, _ := appProfile(t)
	db := filepath.Join(t.TempDir(), "restored.db")
	appMust(t, RestoreSnapshot(db, m, file, pin))
	a := openRestored(t, db, pin)
	matchApplications(t, f.app, a)
	if f.app.SnapshotSuccessor() != nil || a.SnapshotSuccessor().Height != 3 {
		t.Fatal("incorrect base")
	}
	a.SnapshotSuccessor().AppHash[0] ^= 1
	if !bytes.Equal(a.SnapshotSuccessor().AppHash, f.successor.AppHash) {
		t.Fatal("base aliased the caller")
	}
	if root, err := a.Store().HistoricalRoot(0); err != nil || root != f.app.GenesisRoot() {
		t.Fatal("missing genesis", err)
	}
	if _, err := a.Store().HistoricalRoot(1); !errors.Is(err, utxo.ErrHeight) {
		t.Fatal("unavailable history reported as present", err)
	}
	if _, err := a.CheckDecision(&abci.RequestFinalizeBlock{Height: 1}); !errors.Is(err, utxo.ErrHeight) {
		t.Fatal("accepted pruned decision", err)
	}
	req := signedRequest(t, a, f.current)
	_, err := a.FinalizeBlock(ctx, req)
	appMust(t, err)
	_, err = a.Commit(ctx, nil)
	appMust(t, err)
	matchApplications(t, f.app, a)
	same, err := a.ExportSnapshot(file+".again", f.signed(t, f.successor, types.BlockIDFlagCommit))
	appMust(t, err)
	if same != pin {
		t.Fatal("snapshot changed on restoration")
	}
	if _, err := a.ExportSnapshot(file+".old", f.signed(t, f.current, types.BlockIDFlagCommit)); err == nil {
		t.Fatal("exported discarded history")
	}
	applyBoth(t, f.app, a, f.successor)
	s, _ := a.Store().Tip()
	coin, err := a.Store().Lookup(f.points[2])
	appMust(t, err)
	transfer, _ := signLedger(t, s, f.points[2], coin, 8)
	_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	claim, err := qclaims.Sign(sk, s.network, 0, s.counters.Redeemed[0], utxo.AmountFromUint64(10))
	appMust(t, err)
	var owners [4]utxo.Hash
	for i, v := range s.validators {
		owners[i] = v.Owner
	}
	batch := qclaims.New(s.network, 4, owners, s.counters, s.Totals())
	output, err := batch.Accept(claim)
	appMust(t, err)
	fourth := snapshotNext(t, f.app, f.successor, transfer, claim)
	applyBoth(t, f.app, a, fourth)
	appMust(t, a.Close())
	a = openRestored(t, db, pin)
	matchApplications(t, f.app, a)
	point := utxo.Outpoint{TxID: output.ID}
	payment, err := a.Store().Lookup(point)
	appMust(t, err)
	if payment.First != 5 {
		t.Fatal("lost claim maturity")
	}
	s, _ = a.Store().Tip()
	spend, _ := signLedger(t, s, point, payment, 1)
	fifth := snapshotNext(t, f.app, fourth, spend)
	next := f.signed(t, fifth, types.BlockIDFlagNil)
	renewed, err := a.ExportSnapshot(file+".renewed", next)
	appMust(t, err)
	independent, err := f.app.ExportSnapshot(file+".full", next)
	appMust(t, err)
	if renewed != independent {
		t.Fatal("renewed checkpoint differs from full replay")
	}
	inspection := inspectFixture(t, ledgerManifest(t), file+".renewed", renewed)
	if inspection.Height != 4 || inspection.LiveCoins != 3 || inspection.IDs != 7 ||
		inspection.Redeemed != s.Counters().Redeemed || inspection.Redeemed[0] != utxo.AmountFromUint64(10) ||
		inspection.Live != s.Live() || inspection.Burned != s.Totals().Burned {
		t.Fatal("claim and transfer missing from verified inspection")
	}
	public, err := ReadSnapshot(file+".renewed", ledgerManifest(t), renewed)
	appMust(t, err)
	if public.Coins[point] != payment || public.Successor.Height != 5 {
		t.Fatal("claim absent from portable state")
	}
	if _, present := public.Coins[f.points[2]]; present {
		t.Fatal("spent output resurrected")
	}
	db2 := filepath.Join(t.TempDir(), "second.db")
	appMust(t, RestoreSnapshot(db2, m, file+".renewed", renewed))
	b := openRestored(t, db2, renewed)
	matchApplications(t, f.app, b)
	applyBoth(t, f.app, b, fifth)
	headers := []*types.SignedHeader{
		f.signed(t, f.successor, types.BlockIDFlagCommit),
		f.signed(t, fourth, types.BlockIDFlagCommit),
		next,
	}
	window := compareWindowExports(t, f.app, headers)
	if w := compareWindowExports(t, b, headers[2:]); !reflect.DeepEqual(w.Rows, window.Rows[2:]) {
		t.Fatal("restored window disagrees with full history")
	}
	if _, err := b.SnapshotWindow(ctx, headers); err == nil {
		t.Fatal("measured a row below the restored base")
	}
	appMust(t, b.Close())
	matchApplications(t, f.app, openRestored(t, db2, renewed))
}

func TestSnapshotHistoricalBoundary(t *testing.T) {
	f := makeWallet(t)
	dir := t.TempDir()
	file, db := filepath.Join(dir, "one.bin"), filepath.Join(dir, "one.db")
	raw, _ := appProfile(t)
	pin, err := f.app.ExportSnapshot(file, f.signed(t, f.current, types.BlockIDFlagAbsent))
	appMust(t, err)
	appMust(t, RestoreSnapshot(db, raw, file, pin))
	a := openRestored(t, db, pin)
	req := signedRequest(t, a, f.current)
	_, err = a.FinalizeBlock(t.Context(), req)
	appMust(t, err)
	if _, err := a.ExportSnapshot(file+".pending", f.signed(t, f.current, types.BlockIDFlagAbsent)); err == nil {
		t.Fatal("exported an uncommitted preview")
	}
	appMust(t, a.Close())
	a = openRestored(t, db, pin)
	if s, _ := a.Store().Tip(); s.Height() != 1 {
		t.Fatal("preview persisted")
	}
	bad := signedRequest(t, a, f.current)
	bad.Hash = bytes.Clone(bad.Hash)
	bad.Hash[0] ^= 1
	if _, err := a.FinalizeBlock(t.Context(), bad); err == nil {
		t.Fatal("accepted wrong first suffix block")
	}
	appMust(t, a.Close())
	a = openRestored(t, db, pin)
	_, err = a.FinalizeBlock(t.Context(), req)
	appMust(t, err)
	_, err = a.Commit(t.Context(), nil)
	appMust(t, err)
	matchApplications(t, f.app, a)
	req.ProposerAddress = bytes.Clone(a.doc.Validators[1].Address)
	if _, err := a.FinalizeBlock(t.Context(), req); !errors.Is(err, utxo.ErrConflictingBlock) {
		t.Fatal("accepted conflicting historical request", err)
	}
}

func TestSnapshotRejectsInvalidSourceAndDestination(t *testing.T) {
	f, file, pin := snapshotFixture(t)
	raw, _ := appProfile(t)
	manifest := ledgerManifest(t)
	db := filepath.Join(t.TempDir(), "candidate")
	wrong := pin
	wrong[0] ^= 1
	for _, h := range []*types.SignedHeader{nil, {}, f.altered(t, func(h *types.Header) { h.AppHash = make([]byte, 32) }),
		f.altered(t, func(h *types.Header) { h.LastResultsHash = sm.TxResultsHash(nil) }),
		f.altered(t, func(h *types.Header) { h.LastBlockID.Hash = make([]byte, 32) })} {
		if _, err := f.app.ExportSnapshot(db, h); err == nil {
			t.Fatal("accepted inconsistent signed evidence")
		}
	}
	if _, err := OpenSnapshot(db, manifest, pin); err == nil {
		t.Fatal("opened an absent candidate")
	}
	if _, err := OpenSnapshotApplication(db, raw, pin); err == nil {
		t.Fatal("opened an absent application")
	}
	if err := RestoreSnapshot(db, raw, file, wrong); err == nil {
		t.Fatal("restored with wrong pin")
	}
	foreign := bytes.Clone(manifest)
	foreign[4] ^= 1
	if _, err := ReadSnapshot(file, foreign, pin); err == nil {
		t.Fatal("accepted a foreign manifest")
	}
	if _, err := os.Lstat(db); !os.IsNotExist(err) {
		t.Fatal("failed operation published a file")
	}
	appMust(t, RestoreSnapshot(db, raw, file, pin))
	if err := RestoreSnapshot(db, raw, file, pin); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote existing database", err)
	}
	if _, err := f.app.ExportSnapshot(file, f.signed(t, f.successor, types.BlockIDFlagCommit)); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote existing snapshot", err)
	}
	if _, err := Open(db, manifest); err == nil {
		t.Fatal("opened snapshot as full history")
	}
	if _, err := OpenSnapshot(db, manifest, wrong); err == nil {
		t.Fatal("opened with wrong pin")
	}
	if _, err := OpenSnapshotApplication(db, raw, utxo.Hash{}); err == nil {
		t.Fatal("accepted missing pin")
	}
	full := f.app.store.db.Path()
	appMust(t, f.app.Close())
	if _, err := OpenSnapshot(full, manifest, pin); err == nil {
		t.Fatal("silently switched to a full-history database")
	}
	appMust(t, os.Remove(file))
	a := openRestored(t, db, pin)
	appMust(t, a.Store().Audit())
}

func TestSnapshotRejectsCorruptPayload(t *testing.T) {
	_, file, pin := snapshotFixture(t)
	original, err := os.ReadFile(file)
	appMust(t, err)
	if sha256.Sum256(original) != pin {
		t.Fatal("wrong file digest")
	}
	manifest := ledgerManifest(t)
	cert := len(snapshotMagic) + 32 + 8
	row := cert + 4 + int(le.Uint32(original[cert:])) + 32
	decision := row + 4 + int(le.Uint32(original[row:]))
	leaves := decision + 64
	bad := func(raw []byte) {
		t.Helper()
		appMust(t, os.WriteFile(file, raw, 0600))
		// Even a matching file digest cannot replace independent validation.
		if _, err := ReadSnapshot(file, manifest, sha256.Sum256(raw)); err == nil {
			t.Fatal("accepted corrupt representation")
		}
	}
	for _, offset := range []int{0, len(snapshotMagic), cert - 1, cert + 10, row - 1, row + 4, decision - 1, decision, leaves + 4, len(original) - 1} {
		raw := bytes.Clone(original)
		raw[offset] ^= 1
		bad(raw)
	}
	for _, n := range []int{1, cert, cert + 5, row, decision, leaves, len(original) - 1} {
		bad(original[:n])
	}
	for _, i := range []int{cert, row, leaves} {
		raw := bytes.Clone(original)
		le.PutUint32(raw[i:], ^uint32(0))
		bad(raw)
	}
	bad(append(bytes.Clone(original), 1))
	// Remove a permanent ID and repair the count, or duplicate the prior
	// one. The signed root and canonical ordering must still be enforced.
	raw := bytes.Clone(original)
	le.PutUint32(raw[leaves:], le.Uint32(raw[leaves:])-1)
	bad(raw[:len(raw)-34])
	raw = bytes.Clone(original)
	copy(raw[len(raw)-34:], raw[len(raw)-68:len(raw)-34])
	bad(raw)
	appMust(t, os.Truncate(file, maxSnapshotSize+1))
	if _, err := ReadSnapshot(file, manifest, pin); err == nil {
		t.Fatal("read oversized input")
	}
}

func TestSnapshotChecksExecutionInputsAgainstHost(t *testing.T) {
	f, file, _ := snapshotFixture(t)
	s, _ := f.app.Store().Tip()
	first := f.current.Txs[0]
	claim := make([]byte, qclaims.WireSize)
	copy(claim, qclaims.Magic)
	copy(claim[4:], s.network[:])
	for _, invalid := range [][][]byte{
		{[]byte("unknown")}, {first, first}, {claim[:4]}, {claim, claim},
	} {
		if err := snapshotInputs(s.network, invalid); err == nil {
			t.Fatal("accepted malformed snapshot transactions")
		}
	}
	if snapshotInputs(utxo.Hash{}, [][]byte{first}) == nil || snapshotInputs(utxo.Hash{}, [][]byte{claim}) == nil {
		t.Fatal("accepted transactions from another network")
	}
	raw, err := os.ReadFile(file)
	appMust(t, err)
	cert := len(snapshotMagic) + 32 + 8
	at := cert + 4 + int(le.Uint32(raw[cert:])) + 32
	row := raw[at+4 : at+4+int(le.Uint32(raw[at:]))]
	idx := raw[at+4+len(row):][:64]
	// A faulty exporter reordered transactions but preserved the execution
	// root, result count, request digest and internally consistent hashes.
	block, err := decodeBlock(2, row[64:])
	appMust(t, err)
	block.Transactions[1], block.Transactions[0] = block.Transactions[0], block.Transactions[1]
	inputs, err := encodeBlock(block)
	appMust(t, err)
	bad, _ := record(utxo.Hash(raw[at-32:at]), utxo.Hash(row[:32]), 2, inputs)
	copy(row, bad)
	copy(idx, fingerprint(utxo.Hash(idx[:32]), row))
	pin := sha256.Sum256(raw)
	appMust(t, os.WriteFile(file, raw, 0600))
	m, _ := appProfile(t)
	db := filepath.Join(t.TempDir(), "candidate")
	appMust(t, RestoreSnapshot(db, m, file, pin))
	a := openRestored(t, db, pin)
	req := signedRequest(t, a, f.current)
	if _, err := a.CheckDecision(req); !errors.Is(err, utxo.ErrConflictingBlock) {
		t.Fatal("accepted inconsistent host decision", err)
	}
	if _, err := a.FinalizeBlock(t.Context(), req); !errors.Is(err, utxo.ErrConflictingBlock) {
		t.Fatal("retried inconsistent execution", err)
	}
}

func TestSnapshotBatchRebuild(t *testing.T) {
	g, err := New(ledgerManifest(t))
	appMust(t, err)
	// Cross a reconstruction batch boundary with permanent IDs that no
	// longer have live outputs. Compare with the single-shot tree root.
	records := maps.Clone(g.changes)
	for i := range 4100 {
		id := sha256.Sum256(heightKey(int64(i)))
		records[string(idKey(id))] = []byte{1}
	}
	raw := le.AppendUint32(nil, uint32(len(records)))
	for _, k := range slices.Sorted(maps.Keys(records)) {
		raw = append(raw, k...)
		raw = append(raw, records[k]...)
	}
	db, err := bolt.Open(filepath.Join(t.TempDir(), "scratch"), 0600, &bolt.Options{NoSync: true})
	appMust(t, err)
	defer db.Close()
	s := snapshotData{base: checkpoint{state: *g}, leaves: raw}
	appMust(t, db.View(func(tx *bolt.Tx) error {
		var err error
		s.base.root, err = qtree.Preview(tx, records)
		return err
	}))
	appMust(t, s.verifyTree(*g))
	_, err = s.rebuild(db, *g)
	appMust(t, err)
}

func TestSnapshotFailedRebuildCleanup(t *testing.T) {
	_, file, pin := snapshotFixture(t)
	manifest := ledgerManifest(t)
	engine, _ := appProfile(t)
	s, g, raw, err := loadSnapshotFile(file, manifest, pin, false)
	appMust(t, err)
	// Keep the signed successor, input checks and canonical encoding valid.
	// Extra spent IDs force multiple commits before the root mismatch.
	rows := make(map[string][]byte)
	appMust(t, walkSnapshot(s.leaves, func(k, v []byte) error {
		rows[string(k)] = v
		return nil
	}))
	for i := range 4097 {
		rows[string(idKey(sha256.Sum256(heightKey(int64(i)))))] = []byte{1}
	}
	changed := bytes.Clone(raw[:len(raw)-len(s.leaves)])
	changed = le.AppendUint32(changed, uint32(len(rows)))
	for _, k := range slices.Sorted(maps.Keys(rows)) {
		changed = append(changed, k...)
		changed = append(changed, rows[k]...)
	}
	bad := sha256.Sum256(changed)
	_, err = decodeSnapshot(changed, manifest, bad, g, false)
	appMust(t, err)
	appMust(t, os.WriteFile(file, changed, 0600))
	dir := t.TempDir()
	for _, env := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(env, dir)
	}
	target := filepath.Join(dir, "restored.db")
	if err := RestoreSnapshot(target, engine, file, bad); !errors.Is(err, errSnapshot) {
		t.Fatal("expected a commitment mismatch during restore", err)
	}
	f, view, err := FollowSnapshot(file, manifest, bad)
	if f != nil || view != nil || !errors.Is(err, errSnapshot) {
		t.Fatal("unexpected follower result", err)
	}
	files, err := os.ReadDir(dir)
	appMust(t, err)
	if len(files) != 0 {
		t.Fatal("left a partial database or scratch directory", files)
	}
	appMust(t, os.WriteFile(file, raw, 0600))
	f, view, err = FollowSnapshot(file, manifest, pin)
	appMust(t, err)
	appMust(t, f.Close())
	if view == nil || !bytes.Equal(view.Successor.AppHash, s.base.root[:]) {
		t.Fatal("retry did not recover the signed wallet view")
	}
	appMust(t, RestoreSnapshot(target, engine, file, pin))
	appMust(t, openRestored(t, target, pin).Store().Audit())
}

func TestSnapshotStoreCorruption(t *testing.T) {
	f, file, pin := snapshotFixture(t)
	raw, _ := appProfile(t)
	for _, mode := range []string{"payload", "base", "identity", "missing", "gap", "decision", "before base"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ledger")
			appMust(t, RestoreSnapshot(path, raw, file, pin))
			a := openRestored(t, path, pin)
			_, err := a.FinalizeBlock(t.Context(), signedRequest(t, a, f.successor))
			appMust(t, err)
			_, err = a.Commit(t.Context(), nil)
			appMust(t, err)
			appMust(t, a.store.db.Update(func(tx *bolt.Tx) error {
				j, d := tx.Bucket(journal), tx.Bucket(decisions)
				switch mode {
				case "payload":
					b := tx.Bucket(snapshotBucket)
					v := bytes.Clone(b.Get(snapshotKey))
					v[0] ^= 1
					return b.Put(snapshotKey, v)
				case "base":
					return j.Delete(heightKey(2))
				case "identity":
					return d.Put(heightKey(2), fingerprint(utxo.Hash{1}, j.Get(heightKey(2))))
				case "missing":
					return j.Delete(heightKey(3))
				case "gap":
					return j.Put(heightKey(1), j.Get(heightKey(2)))
				case "before base":
					return d.Put(heightKey(1), bytes.Clone(d.Get(heightKey(2))))
				default:
					return d.Delete(heightKey(3))
				}
			}))
			if err := a.store.Audit(); err == nil {
				t.Fatal("audit accepted damaged data")
			}
			appMust(t, a.Close())
			if _, err := OpenSnapshot(path, ledgerManifest(t), pin); err == nil {
				t.Fatal("reopened damaged data")
			}
		})
	}
}

func TestSnapshotPublicationFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot")
	fault := errors.New("interrupted write")
	err := publishSnapshot(path, func(tmp string) error {
		appMust(t, os.WriteFile(tmp, []byte("partial"), 0600))
		return fault
	})
	if !errors.Is(err, fault) {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("published partial data", files, err)
	}
	err = publishSnapshot(path, func(tmp string) error {
		return os.WriteFile(path, []byte("other"), 0600)
	})
	raw, readErr := os.ReadFile(path)
	if !errors.Is(err, os.ErrExist) || readErr != nil || string(raw) != "other" {
		t.Fatal("replaced a concurrent destination", err, readErr)
	}
	st, err := os.Lstat(path)
	appMust(t, err)
	appMust(t, os.Rename(path, path+".moved"))
	if f, err := existingFile(st)(path, os.O_RDWR|os.O_CREATE, 0600); err == nil {
		f.Close()
		t.Fatal("recreated missing candidate")
	}
	appMust(t, os.WriteFile(path, []byte("different"), 0600))
	if f, err := existingFile(st)(path, os.O_RDWR|os.O_CREATE, 0600); err == nil {
		f.Close()
		t.Fatal("opened replacement file")
	}
}
