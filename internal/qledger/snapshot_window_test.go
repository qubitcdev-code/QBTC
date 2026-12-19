package qledger

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cometbft/cometbft/types"
	bolt "go.etcd.io/bbolt"
)

func TestSnapshotWindowSizes(t *testing.T) {
	const max = 32 << 20
	const cert = 13567
	c := snapshotCounts{ids: 970000, coins: 1024}
	row := max - 164 - cert - 421 - 970000*34 - 1024*94
	for _, delta := range []int{-1, 0, 1} {
		r, err := c.measure(cert, row+delta)
		appMust(t, err)
		if r.RequiredBytes != int64(max+delta) || r.FitsBytes != (delta <= 0) || !r.FitsCoins || (r.Version == 2) != (delta <= 0) {
			t.Fatal(r)
		}
	}
	for _, tt := range []struct {
		ids, coins  int64
		bytes, live bool
		version     int
	}{
		{262142, 1, true, true, 1},
		{262143, 1, true, true, 2},
		{17485, 262143, true, true, 2},
		{17486, 262144, true, false, 0},
		{991024, 0, false, true, 0},
		{991024, 262144, false, false, 0},
	} {
		r, err := (snapshotCounts{tt.ids, tt.coins}).measure(cert, 120)
		appMust(t, err)
		if r.FitsBytes != tt.bytes || r.FitsCoins != tt.live || r.Version != tt.version || r.Records != tt.ids+tt.coins+1 {
			t.Fatal(r)
		}
		raw, err := json.Marshal(r)
		appMust(t, err)
		var fields map[string]any
		appMust(t, json.Unmarshal(raw, &fields))
		if _, ok := fields["snapshot_version"]; ok != (tt.version != 0) {
			t.Fatal("incorrect version field")
		}
	}
	for _, bad := range []snapshotCounts{{-1, 1}, {1, -1}, {math.MaxInt64, 1}, {1, math.MaxInt64}} {
		if _, err := bad.measure(cert, 100); err == nil {
			t.Fatal("accepted bad counts", bad)
		}
	}
	for _, bad := range [][2]int{{0, 100}, {maxSnapshotHeader + 1, 100}, {1, 63}, {1, maxSnapshotRow + 1}} {
		if _, err := c.measure(bad[0], bad[1]); err == nil {
			t.Fatal("accepted bad length", bad)
		}
	}
}

func compareWindowExports(t *testing.T, a *Application, headers []*types.SignedHeader) SnapshotWindow {
	t.Helper()
	w, err := a.SnapshotWindow(t.Context(), headers)
	appMust(t, err)
	if len(w.Rows) != len(headers) || w.Latest == nil || *w.Latest != w.Tip-1 || w.MaxBytes != 32<<20 || w.MaxCoins != 262143 {
		t.Fatal("wrong range", w)
	}
	for i, s := range headers {
		r := w.Rows[i]
		file := filepath.Join(t.TempDir(), "measured")
		pin, err := a.ExportSnapshot(file, s)
		appMust(t, err)
		measured := inspectFixture(t, ledgerManifest(t), file, pin)
		cert, err := s.ToProto().Marshal()
		appMust(t, err)
		if r.Height != s.Height-1 || r.Height != measured.Height || r.RequiredBytes != int64(measured.Bytes) ||
			r.Version != measured.Version || r.Records != int64(measured.Records) || r.IDs != int64(measured.IDs) ||
			r.LiveCoins != int64(measured.LiveCoins) || r.CertificateBytes != len(cert) || !r.FitsBytes || !r.FitsCoins ||
			w.ChainID != measured.Chain || w.Manifest != measured.ManifestSHA || r.AppHash != measured.Root || r.ResultsHash != measured.Results {
			t.Fatalf("window and export disagree: %+v vs %+v", r, measured)
		}
	}
	return w
}

func TestSnapshotWindowSignedHistory(t *testing.T) {
	f := makeWallet(t)
	a := f.app
	second := f.signed(t, f.current, types.BlockIDFlagAbsent)
	third := f.signed(t, f.successor, types.BlockIDFlagCommit)
	checkFailure := func(ctx context.Context, headers ...*types.SignedHeader) {
		t.Helper()
		w, err := a.SnapshotWindow(ctx, headers)
		if err == nil || !reflect.DeepEqual(w, SnapshotWindow{}) {
			t.Fatal("partial or successful window", w)
		}
	}
	checkFailure(t.Context())
	checkFailure(t.Context(), nil)
	checkFailure(t.Context(), third)
	req := signedRequest(t, a, f.successor)
	_, err := a.FinalizeBlock(t.Context(), req)
	appMust(t, err)
	checkFailure(t.Context(), second)
	_, err = a.Commit(t.Context(), nil)
	appMust(t, err)
	headers := []*types.SignedHeader{second, third}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if w, err := a.SnapshotWindow(ctx, headers); !errors.Is(err, context.Canceled) || len(w.Rows) != 0 {
		t.Fatal(w, err)
	}
	checkFailure(t.Context(), third, second)
	checkFailure(t.Context(), nil, third)
	bad := f.signed(t, f.current, types.BlockIDFlagCommit)
	bad.Commit.Signatures[0].Signature[0] ^= 1
	checkFailure(t.Context(), bad, third)
	w := compareWindowExports(t, a, headers)
	if w.Rows[0].CertificateBytes >= w.Rows[1].CertificateBytes || w.Rows[0].IDs != 2 || w.Rows[1].IDs != 5 ||
		w.Rows[0].LiveCoins != 2 || w.Rows[1].LiveCoins != 2 || w.Rows[1].AppHash != hex.EncodeToString(f.successor.AppHash) {
		t.Fatal(w)
	}
}

func TestSnapshotWindowSuccessorMismatch(t *testing.T) {
	for _, mismatch := range []string{"different block", "time", "transactions"} {
		t.Run(mismatch, func(t *testing.T) {
			f := makeWallet(t)
			s, _ := f.app.Store().Tip()
			point := f.points[2]
			coin, err := f.app.Store().Lookup(point)
			appMust(t, err)
			spend, _ := signLedger(t, s, point, coin, 1)
			other := snapshotNext(t, f.app, f.current, spend)
			header := f.signed(t, f.successor, types.BlockIDFlagCommit)
			alternate := f.signed(t, other, types.BlockIDFlagCommit)
			appMust(t, f.light.VerifyHeader(3, header))
			appMust(t, f.light.VerifyHeader(3, alternate))
			req := signedRequest(t, f.app, f.successor)
			switch mismatch {
			case "different block":
				header = alternate
			case "time":
				req.Time = req.Time.Add(time.Nanosecond)
			case "transactions":
				req.Txs = other.Txs.ToSliceOfBytes()
			}
			// Test the application layer without the additional offline
			// engine check. A consistent decision alone is insufficient.
			_, err = f.app.FinalizeBlock(t.Context(), req)
			appMust(t, err)
			_, err = f.app.Commit(t.Context(), nil)
			appMust(t, err)
			w, err := f.app.SnapshotWindow(t.Context(), []*types.SignedHeader{header})
			if err == nil || !reflect.DeepEqual(w, SnapshotWindow{}) {
				t.Fatal("accepted a mismatched successor", w)
			}
		})
	}
}

func TestSnapshotWindowMissingRecords(t *testing.T) {
	for _, test := range []struct {
		name   string
		bucket []byte
		height int64
	}{
		{"earlier row", journal, 1},
		{"earlier decision", decisions, 1},
		{"tip decision", decisions, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := makeWallet(t)
			headers := []*types.SignedHeader{f.signed(t, f.current, types.BlockIDFlagCommit)}
			compareWindowExports(t, f.app, headers)
			appMust(t, f.app.store.db.Update(func(tx *bolt.Tx) error {
				return tx.Bucket(test.bucket).Delete(heightKey(test.height))
			}))
			w, err := f.app.SnapshotWindow(t.Context(), headers)
			if err == nil || !reflect.DeepEqual(w, SnapshotWindow{}) {
				t.Fatal("accepted missing local record", w)
			}
		})
	}
}

func TestSnapshotWindowRange(t *testing.T) {
	f := makeWallet(t)
	prev := f.successor
	headers := []*types.SignedHeader{f.signed(t, f.current, types.BlockIDFlagCommit)}
	for len(headers) < 80 {
		_, err := f.app.FinalizeBlock(t.Context(), signedRequest(t, f.app, prev))
		appMust(t, err)
		_, err = f.app.Commit(t.Context(), nil)
		appMust(t, err)
		headers = append(headers, f.signed(t, prev, types.BlockIDFlagCommit))
		prev = snapshotNext(t, f.app, prev)
	}
	if w, err := f.app.SnapshotWindow(t.Context(), headers); err == nil || w.Rows != nil {
		t.Fatal("accepted 80 blocks")
	}
	for _, n := range []int{1, 79} {
		w, err := f.app.SnapshotWindow(t.Context(), headers[len(headers)-n:])
		appMust(t, err)
		if len(w.Rows) != n || w.Rows[0].Height != 81-int64(n) || w.Latest == nil || *w.Latest != 80 {
			t.Fatal("incorrect retained interval", w)
		}
	}
}
