package nativelab

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	core "github.com/cometbft/cometbft/rpc/core/types"
)

// This format is for short QNR1 rehearsals. Limits include every LF.
const (
	archiveFormat      = "QNR1-history-v1"
	archiveHeightLimit = 4096
	archiveLineLimit   = 8 << 20
	archiveSizeLimit   = 128 << 20
)

type archiveHeader struct {
	Format string `json:"format"`
	Height int64  `json:"height"`
}

// Export stages the exact RPC records verified by Replay before writing.
// The first line is a header. Each height has commit, block and results
// lines in that order, except H+1 which has only commit and block.
func Export(ctx context.Context, src History, manifest []byte, height int64, w io.Writer) (*Report, error) {
	if src == nil || w == nil || height < 1 || height > archiveHeightLimit {
		return nil, errInvalid
	}
	var buf bytes.Buffer
	a := &archiveHistory{src: src, out: &buf}
	if err := a.record(archiveHeader{archiveFormat, height}); err != nil {
		return nil, err
	}
	report, err := Replay(ctx, a, manifest, height)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if _, err = buf.WriteTo(w); err != nil {
		return nil, err
	}
	return report, nil
}

// Offline verifies a complete archive against the caller's trusted manifest
// and requested height. No embedded report or network access is required.
func Offline(ctx context.Context, r io.Reader, manifest []byte, height int64) (*Report, error) {
	if r == nil || height < 1 || height > archiveHeightLimit {
		return nil, errInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a := newArchiveReader(r)
	var header archiveHeader
	if err := a.record(&header); err != nil {
		return nil, err
	}
	if header != (archiveHeader{archiveFormat, height}) {
		return nil, fmt.Errorf("unexpected archive format or height")
	}
	report, err := Replay(ctx, a, manifest, height)
	if err != nil {
		return nil, err
	}
	if _, err = a.in.ReadByte(); err != io.EOF {
		return nil, fmt.Errorf("expected EOF after signed successor")
	}
	return report, nil
}

func newArchiveReader(r io.Reader) *archiveHistory {
	return &archiveHistory{in: bufio.NewReader(io.LimitReader(r, archiveSizeLimit+1))}
}

// OfflineAt verifies the entire height-H archive, including its signed
// successor and EOF, before replaying a checkpoint from the same bytes.
func OfflineAt(ctx context.Context, r io.Reader, manifest []byte, height, at int64) (*Report, error) {
	if r == nil || at < 1 || at > height {
		return nil, errInvalid
	}
	if at == height {
		return Offline(ctx, r, manifest, height)
	}
	var verified bytes.Buffer
	if _, err := Offline(ctx, io.TeeReader(r, &verified), manifest, height); err != nil {
		return nil, err
	}
	// The verified header names the full archive. Replay stops after the
	// requested checkpoint's successor, before that successor's results.
	a := newArchiveReader(&verified)
	var header archiveHeader
	if err := a.record(&header); err != nil {
		return nil, err
	}
	return Replay(ctx, a, manifest, at)
}

// Replay controls the record order and checks all payload heights. Export
// returns freshly decoded values too, so it authenticates the serialized
// data even if an RPC source has cached block hashes.
type archiveHistory struct {
	src  History
	out  *bytes.Buffer
	in   *bufio.Reader
	size int
}

func (a *archiveHistory) record(v any) error {
	if a.out != nil {
		raw, err := cmtjson.Marshal(v)
		if err != nil {
			return err
		}
		if len(raw) >= archiveLineLimit || len(raw) >= archiveSizeLimit-a.out.Len() {
			return fmt.Errorf("archive size limit exceeded")
		}
		a.out.Write(raw)
		a.out.WriteByte('\n')
		return nil
	}
	var line []byte
	for {
		fragment, err := a.in.ReadSlice('\n')
		a.size += len(fragment)
		if len(line)+len(fragment) > archiveLineLimit || a.size > archiveSizeLimit {
			return fmt.Errorf("archive size limit exceeded")
		}
		line = append(line, fragment...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return fmt.Errorf("incomplete archive record: %w", err)
		}
		break
	}
	return decodeRecord(line[:len(line)-1], v)
}

// The pinned Comet codec defines the only accepted spelling. Re-encoding
// also rejects duplicate keys, unknown fields and extra JSON values.
func decodeRecord(raw []byte, v any) error {
	if err := cmtjson.Unmarshal(raw, v); err != nil {
		return err
	}
	canonical, err := cmtjson.Marshal(v)
	if err != nil {
		return err
	}
	if !bytes.Equal(raw, canonical) {
		return fmt.Errorf("noncanonical archive record")
	}
	return nil
}

func archiveRPC[T any](a *archiveHistory, ctx context.Context, h *int64, fetch func(History, context.Context, *int64) (*T, error)) (*T, error) {
	var value T
	if a.out == nil {
		if err := a.record(&value); err != nil {
			return nil, err
		}
	} else {
		item, err := fetch(a.src, ctx, h)
		if err != nil {
			return nil, err
		}
		if item == nil {
			return nil, errInvalid
		}
		// Normalize Go-only nil/empty distinctions through the RPC codec.
		initial, err := cmtjson.Marshal(item)
		if err != nil {
			return nil, err
		}
		if len(initial) >= archiveLineLimit {
			return nil, fmt.Errorf("archive record too large")
		}
		var normalized T
		if err = cmtjson.Unmarshal(initial, &normalized); err != nil {
			return nil, err
		}
		start := a.out.Len()
		if err = a.record(&normalized); err != nil {
			return nil, err
		}
		if err = decodeRecord(a.out.Bytes()[start:a.out.Len()-1], &value); err != nil {
			return nil, err
		}
	}
	return &value, nil
}

func (a *archiveHistory) Commit(ctx context.Context, h *int64) (*core.ResultCommit, error) {
	return archiveRPC(a, ctx, h, History.Commit)
}

func (a *archiveHistory) Block(ctx context.Context, h *int64) (*core.ResultBlock, error) {
	return archiveRPC(a, ctx, h, History.Block)
}

func (a *archiveHistory) BlockResults(ctx context.Context, h *int64) (*core.ResultBlockResults, error) {
	return archiveRPC(a, ctx, h, History.BlockResults)
}
