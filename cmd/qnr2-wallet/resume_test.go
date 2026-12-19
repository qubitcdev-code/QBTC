package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	bolt "go.etcd.io/bbolt"
)

// Include both bbolt metadata pages so even a transaction writing the
// same checkpoint values is observable.
func resumeFiles(t *testing.T, p *followFixture) [2][32]byte {
	t.Helper()
	var hashes [2][32]byte
	for i, file := range []string{p.base.path, filepath.Join(p.dir, "checkpoint.db")} {
		raw, err := os.ReadFile(file)
		must(t, err)
		hashes[i] = sha256.Sum256(raw)
	}
	return hashes
}

// Store a real signed checkpoint even when its time has already expired.
// Reopening must authenticate it using the normal checkpoint reader.
func saveResumeTarget(t *testing.T, p *followFixture, w *wallet, height int64) {
	t.Helper()
	raw, err := cmtjson.Marshal(&p.commits[height+1].SignedHeader)
	must(t, err)
	must(t, w.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(checkpointBucket).Put(checkpointKey, raw)
	}))
	must(t, w.Close())
}

type resumePeer struct {
	*followFixture
	headers []int64
}

func (p *resumePeer) Commit(ctx context.Context, h *int64) (*ctypes.ResultCommit, error) {
	if h != nil {
		p.headers = append(p.headers, *h)
	}
	return p.followFixture.Commit(ctx, h)
}

func TestResumeBudgets(t *testing.T) {
	for _, gap := range []int64{0, 1, 128, 129, 512, 513} {
		t.Run(strconv.FormatInt(gap, 10), func(t *testing.T) {
			p := timedFollowFixture(t, max(6, 1+gap), 40*time.Second)
			source := p.base
			source.resumeBlocks = 512
			w := p.open(t, true, p.base)
			saveResumeTarget(t, p, w, 1+gap)
			before := resumeFiles(t, p)
			p.reads, p.tips = 0, 0
			p.onRead = func(h int64) {
				if h != int64(p.reads)+1 {
					t.Fatalf("unexpected block %d at read %d", h, p.reads)
				}
			}
			w = p.open(t, false, source)
			peer := &resumePeer{followFixture: p}
			w.peer = peer
			err := w.resumeIndex(t.Context(), source.resumeBlocks)
			if gap == 513 {
				if !errors.Is(err, errResumeLimit) || p.reads != 0 || len(peer.headers) != 0 {
					t.Fatalf("expected rejection before reads, got %v", err)
				}
			} else {
				must(t, err)
				if int64(p.reads) != gap || int64(len(peer.headers)) != max(0, gap-1) ||
					w.follow.active.signed.Height != gap+2 || w.index.signed.Height != 2 {
					t.Fatal("incorrect replay bounds or owner heights")
				}
				for i, h := range peer.headers {
					if h != int64(i)+3 {
						t.Fatal("unexpected intermediate commit", h)
					}
				}
				if gap >= 128 {
					raw, err := os.ReadFile(p.manifest)
					must(t, err)
					trusted := p.recent
					trusted.follow = false
					check, _, err := trusted.load(raw)
					must(t, err)
					index := w.follow.active
					if index.signed.Height != check.signed.Height || !consistent(index.signed, check.signed) ||
						!reflect.DeepEqual(index.owners, check.owners) {
						t.Fatal("recovered outputs differ from the full snapshot")
					}
				}
			}
			must(t, w.Close())
			if p.tips != 0 || resumeFiles(t, p) != before {
				t.Fatal("startup asked for a tip or wrote local state")
			}
		})
	}
}

func TestResumeThenFollow(t *testing.T) {
	p := timedFollowFixture(t, 259, 23*time.Second)
	w := p.open(t, true, p.base)
	historical := request{Method: "discover", Owner: p.owner}
	history := walletPage(t, w, historical)
	p.tip = 131
	_, err := w.execute(t.Context(), request{Method: "status"})
	must(t, err)
	must(t, w.Close())
	before := resumeFiles(t, p)
	p.reads, p.tips = 0, 0
	source := p.base
	source.resumeBlocks = 128
	w = p.open(t, false, source)
	if err := w.resumeIndex(t.Context(), source.resumeBlocks); !errors.Is(err, errResumeLimit) || p.reads+p.tips != 0 {
		t.Fatal("ignored the operator budget", err)
	}
	must(t, w.Close())
	source.resumeBlocks = 129
	w = p.open(t, false, source)
	must(t, w.resumeIndex(t.Context(), source.resumeBlocks))
	if p.reads != 129 || p.tips != 0 || resumeFiles(t, p) != before || !reflect.DeepEqual(walletPage(t, w, historical), history) {
		t.Fatal("failed to reconstruct the status checkpoint without changes")
	}
	live := request{Method: "discover_live", Owner: p.owner}
	pinned := live
	pinned.AtSuccessor = checkpointOf(&p.commits[131].SignedHeader).Successor
	first := walletPage(t, w, pinned)
	if first.Height != 130 || first.NextCursor == "" || first.BaseHeight != 1 || first.TotalAtoms != "1609" {
		t.Fatal("bad resumed page")
	}
	block := p.blocks[200]
	delete(p.blocks, 200)
	p.tip = 259
	refusePage(t, w, live, errUnavailable)
	p.blocks[200] = block
	reads := p.reads
	p.tip = 260
	refusePage(t, w, live, errFollowLag)
	pinned.AtSuccessor, pinned.Cursor = "", first.NextCursor
	last := walletPage(t, w, pinned)
	if last.Height != 130 || last.Offset != 16 || len(last.Coins) != 1 || p.reads != reads || resumeFiles(t, p) != before {
		t.Fatal("failed request changed a saved page or bypassed the live limit")
	}
	p.tip = 259
	if page := walletPage(t, w, live); page.Height != 258 || page.BaseHeight != 1 {
		t.Fatal("could not follow 128 more blocks")
	}
	refusePage(t, w, pinned, errRequest)
	if !reflect.DeepEqual(walletPage(t, w, historical), history) {
		t.Fatal("historical view changed after live advance")
	}
}

func TestResumeInterrupted(t *testing.T) {
	p := newFollowFixture(t, 7)
	source := p.base
	source.resumeBlocks = 6
	w := p.open(t, true, p.base)
	first := walletPage(t, w, request{Method: "discover_live", Owner: p.owner})
	must(t, w.Close())
	before := resumeFiles(t, p)
	good := p.blocks[5]
	for _, fault := range []string{"missing", "different", "cancel", "deadline"} {
		w = p.open(t, false, source)
		ctx, cancel := context.WithCancel(t.Context())
		want := errUnavailable
		switch fault {
		case "missing":
			delete(p.blocks, 5)
		case "different":
			p.blocks[5] = p.blocks[4]
		case "cancel":
			want = context.Canceled
			p.onRead = func(h int64) {
				if h == 5 {
					cancel()
				}
			}
		case "deadline":
			want = context.DeadlineExceeded
			child, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
			ctx = child
			stop()
		}
		err := w.resumeIndex(ctx, source.resumeBlocks)
		cancel()
		if !errors.Is(err, want) || w.follow.active.signed.Height != 2 ||
			w.last.Height != 8 || !reflect.DeepEqual(w.follow.active.owners, w.index.owners) {
			t.Fatalf("%s exposed partial results or returned %v", fault, err)
		}
		must(t, w.Close())
		p.onRead, p.blocks[5] = nil, good
		if resumeFiles(t, p) != before {
			t.Fatal("changed files on failed startup", fault)
		}
	}
	w = p.open(t, false, source)
	must(t, w.resumeIndex(t.Context(), source.resumeBlocks))
	req := request{Method: "discover_live", Owner: p.owner, AtSuccessor: first.Successor}
	if !reflect.DeepEqual(first, walletPage(t, w, req)) {
		t.Fatal("changed owner page on retry")
	}
	must(t, w.Close())
	if resumeFiles(t, p) != before {
		t.Fatal("wrote a checkpoint on retry")
	}
}

func TestResumeExpired(t *testing.T) {
	p := followTimeline(t, 6, 2*time.Minute, false)
	w := p.open(t, true, p.base)
	saveResumeTarget(t, p, w, 6)
	source := p.base
	source.resumeBlocks = 5
	w = p.open(t, false, source)
	must(t, w.resumeIndex(t.Context(), source.resumeBlocks))
	if w.follow.active.signed.Height != 7 || p.reads != 5 {
		t.Fatal("did not reconstruct expired history")
	}
	req := request{Method: "discover_live", Owner: p.owner}
	refusePage(t, w, req, errStale)
	req.AtSuccessor = checkpointOf(w.last).Successor
	refusePage(t, w, req, errStale)
	if h := walletPage(t, w, request{Method: "discover", Owner: p.owner}); !h.Historical || h.Height != 1 {
		t.Fatal("lost historical index")
	}
}

func TestResumeRequiresFreshScratch(t *testing.T) {
	p := newFollowFixture(t, 7)
	saveResumeTarget(t, p, p.open(t, true, p.base), 7)
	before := resumeFiles(t, p)
	source := p.base
	source.resumeBlocks = 6
	for _, head := range []int64{5, 8} {
		w := p.open(t, false, source)
		// Stage a prefix, including the case where the target was
		// reached but activation could not complete.
		must(t, w.catchUp(t.Context(), &p.commits[head].SignedHeader))
		reads := p.reads
		if err := w.resumeIndex(t.Context(), 3); !errors.Is(err, errFollowState) ||
			w.follow.active.signed.Height != 2 || p.reads != reads {
			t.Fatal("resumed an unpublished prefix", err)
		}
		must(t, w.Close())
	}
	if resumeFiles(t, p) != before {
		t.Fatal("retry modified persistent state")
	}
}

func TestResumeRequiresSavedAnchors(t *testing.T) {
	for _, failure := range []string{"missing live", "missing base", "new base", "older live", "wrong pin", "bad anchor"} {
		t.Run(failure, func(t *testing.T) {
			p := newFollowFixture(t, 6)
			installed, requested := p.base, p.base
			switch failure {
			case "missing base":
				installed = snapshotSource{}
			case "new base":
				requested = p.recent
			case "older live":
				installed, requested = p.recent, p.recent
			case "wrong pin":
				requested.pin = p.recent.pin
			}
			w := p.open(t, true, installed)
			if failure == "bad anchor" {
				must(t, w.db.Update(func(tx *bolt.Tx) error {
					return tx.Bucket(checkpointBucket).Delete(ownerDigestKey)
				}))
			}
			if failure == "missing live" {
				must(t, w.Close())
			} else {
				saveResumeTarget(t, p, w, 4)
			}
			before := resumeFiles(t, p)
			requested.resumeBlocks = 512
			got, err := openWallet(observer, p.manifest, p.pin, p.dir, false, requested)
			if got != nil {
				_ = got.Close()
				t.Fatal("opened with inconsistent anchors")
			}
			if err == nil || resumeFiles(t, p) != before {
				t.Fatal("invalid recovery changed durable state or lacked an error")
			}
		})
	}
}

func TestResumeCLI(t *testing.T) {
	p := newFollowFixture(t, 6)
	base := []string{"--experimental", "--rpc", observer, "--manifest", p.manifest, "--pin", p.pin, "--state", p.dir}
	file := []string{"--snapshot", p.base.path, "--snapshot-pin", p.base.pin}
	gateway := []string{"--listen", testHost, "--follow"}
	call := func(opts ...[]string) error {
		args := append([]string(nil), base...)
		for _, group := range opts {
			args = append(args, group...)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var out bytes.Buffer
		err := run(ctx, args, strings.NewReader(""), &out)
		if err == nil || out.Len() != 0 {
			t.Fatal("unexpected result from startup", err, out.String())
		}
		return err
	}
	for _, value := range []string{"", "0", "513", "02", "+1", "-1", "1.0", " 1", "18446744073709551616", "4k"} {
		if err := call(file, gateway, []string{"--resume-blocks=" + value}); !strings.Contains(err.Error(), "usage:") {
			t.Fatal("invalid budget reached startup", value, err)
		}
	}
	valid := []string{"--resume-blocks", "5"}
	if err := call(file, gateway, valid, valid); !strings.Contains(err.Error(), "usage:") {
		t.Fatal("accepted duplicate resume flag", err)
	}
	for _, err := range []error{
		call(file, gateway, valid, []string{"--init"}), call(file, valid, gateway[:2]),
		call(file, valid, gateway[2:]), call(gateway, valid), call(file[:2], gateway, valid),
	} {
		if !strings.Contains(err.Error(), "--resume-blocks requires") {
			t.Fatal("incomplete options reached startup", err)
		}
	}
	if _, err := os.Stat(p.dir); !os.IsNotExist(err) {
		t.Fatal("unexpected state creation")
	}
	w := p.open(t, true, p.base)
	saveResumeTarget(t, p, w, 1)
	before := resumeFiles(t, p)
	if err := call(file, gateway, valid); !errors.Is(err, context.Canceled) {
		t.Fatal("zero-gap recovery ignored cancellation", err)
	}
	if resumeFiles(t, p) != before {
		t.Fatal("canceled startup changed wallet files")
	}
}
