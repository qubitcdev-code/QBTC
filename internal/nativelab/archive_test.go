package nativelab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	cmtjson "github.com/cometbft/cometbft/libs/json"
)

type shortArchiveWriter struct{}

func (shortArchiveWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestArchiveRoundTrip(t *testing.T) {
	src, _ := auditHistory(t)
	src.commits[4].CanonicalCommit = false
	v, _ := fixture(t)
	manifest := decode(t, v.Manifest)
	ctx := t.Context()
	for height := int64(1); height <= 3; height++ {
		live, err := Replay(ctx, src, manifest, height)
		must(t, err)
		var buf bytes.Buffer
		exported, err := Export(ctx, src, manifest, height, &buf)
		must(t, err)
		if bytes.Count(buf.Bytes(), []byte("\n")) != int(3*height+3) {
			t.Fatal("wrong number of records")
		}
		offline, err := Offline(ctx, &buf, manifest, height)
		must(t, err)
		want, err := json.Marshal(live)
		must(t, err)
		for _, r := range []*Report{exported, offline} {
			got, err := json.Marshal(r)
			must(t, err)
			if !bytes.Equal(got, want) {
				t.Fatal("archive changed report at", height)
			}
		}
	}
	if r, err := Export(ctx, src, manifest, 3, shortArchiveWriter{}); r != nil || !errors.Is(err, io.ErrShortWrite) {
		t.Fatal("ignored short write", err)
	}
}

func TestArchiveRejectsInvalidEvidence(t *testing.T) {
	src, _ := auditHistory(t)
	v, _ := fixture(t)
	manifest := decode(t, v.Manifest)
	ctx := t.Context()
	var buf bytes.Buffer
	_, err := Export(ctx, src, manifest, 3, &buf)
	must(t, err)
	raw := buf.Bytes()
	lines := bytes.Split(raw, []byte("\n"))
	if string(lines[0]) != `{"format":"QNR1-history-v1","height":"3"}` || len(lines) != 13 {
		t.Fatal("unexpected archive schema")
	}
	replace := func(i int, value []byte) []byte {
		parts := append([][]byte(nil), lines...)
		parts[i] = value
		return bytes.Join(parts, []byte("\n"))
	}
	reject := func(label string, b []byte, h int64) {
		t.Helper()
		if r, err := Offline(ctx, bytes.NewReader(b), manifest, h); err == nil || r != nil {
			t.Fatal("accepted", label)
		}
	}
	reject("empty", nil, 3)
	reject("trailing newline", append(bytes.Clone(raw), '\n'), 3)
	reject("trailing garbage", append(bytes.Clone(raw), 'x'), 3)
	reject("missing final LF", raw[:len(raw)-1], 3)
	reject("missing successor", bytes.Join(lines[:11], []byte("\n")), 3)
	reject("wrong height", raw, 2)
	reject("wrong version", bytes.Replace(raw, []byte("history-v1"), []byte("history-v2"), 1), 3)
	reject("duplicate field", replace(0, []byte(`{"format":"QNR1-history-v1","height":"3","height":"3"}`)), 3)
	reject("unknown field", replace(2, append([]byte(`{"x":1,`), lines[2][1:]...)), 3)
	reject("malformed JSON", replace(1, []byte("{")), 3)
	reject("record order", replace(1, lines[2]), 3)
	reject("height order", replace(4, lines[7]), 3)
	reject("wrong results", replace(9, lines[3]), 3)
	reject("line limit", bytes.Repeat([]byte{'x'}, archiveLineLimit+1), 3)
	for _, h := range []int64{-1, 0, archiveHeightLimit + 1} {
		reject("invalid target", raw, h)
		if r, err := Export(ctx, src, manifest, h, io.Discard); r != nil || err == nil {
			t.Fatal("exported invalid height")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if r, err := Offline(canceled, bytes.NewReader(raw), manifest, 3); r != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	bad := bytes.Clone(manifest)
	bad[4] ^= 1
	if r, err := Offline(ctx, bytes.NewReader(raw), bad, 3); r != nil || err == nil {
		t.Fatal("accepted another manifest")
	}
	src.commits[4].Commit.Signatures[0].Signature[0] ^= 1
	broken, err := cmtjson.Marshal(src.commits[4])
	must(t, err)
	reject("bad successor signature", replace(10, broken), 3)
	var invalid bytes.Buffer
	if r, err := Export(ctx, src, manifest, 3, &invalid); r != nil || err == nil || invalid.Len() != 0 {
		t.Fatal("published invalid evidence")
	}
}

func TestArchiveCheckpoint(t *testing.T) {
	src, _ := auditHistory(t)
	v, _ := fixture(t)
	manifest := decode(t, v.Manifest)
	ctx := t.Context()
	var buf bytes.Buffer
	_, err := Export(ctx, src, manifest, 3, &buf)
	must(t, err)
	for k := int64(1); k <= 3; k++ {
		got, err := OfflineAt(ctx, bytes.NewReader(buf.Bytes()), manifest, 3, k)
		must(t, err)
		want, err := Replay(ctx, src, manifest, k)
		must(t, err)
		actual, err := json.Marshal(got)
		must(t, err)
		expected, err := json.Marshal(want)
		must(t, err)
		if !bytes.Equal(actual, expected) {
			t.Fatal("wrong checkpoint", k)
		}
	}
	for _, k := range []int64{-1, 0, 4} {
		if r, err := OfflineAt(ctx, bytes.NewReader(buf.Bytes()), manifest, 3, k); r != nil || err == nil {
			t.Fatal("accepted checkpoint", k)
		}
	}
	lines := bytes.Split(buf.Bytes(), []byte("\n"))
	src.commits[4].Commit.Signatures[0].Signature[0] ^= 1
	lines[10], err = cmtjson.Marshal(src.commits[4])
	must(t, err)
	for _, bad := range [][]byte{bytes.Join(lines, []byte("\n")), append(bytes.Clone(buf.Bytes()), 'x'), buf.Bytes()[:buf.Len()-1]} {
		if r, err := OfflineAt(ctx, bytes.NewReader(bad), manifest, 3, 1); r != nil || err == nil {
			t.Fatal("accepted a valid prefix with an invalid suffix")
		}
	}
}
