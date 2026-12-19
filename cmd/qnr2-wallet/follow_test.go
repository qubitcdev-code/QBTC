package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

type followFixture struct {
	*testPeer
	doc                                          *types.GenesisDoc
	blocks                                       map[int64]*ctypes.ResultBlock
	base, recent                                 snapshotSource
	manifest, pin, dir, owner, recipient, locked string
	reads, tips                                  int
	onRead                                       func(int64)
}

func (p *followFixture) Commit(ctx context.Context, h *int64) (*ctypes.ResultCommit, error) {
	if h == nil {
		p.tips++
	}
	return p.testPeer.Commit(ctx, h)
}

func (p *followFixture) Block(ctx context.Context, h *int64) (*ctypes.ResultBlock, error) {
	if h == nil || ctx.Value(blockKey{}) != true {
		return nil, errUnavailable
	}
	p.reads++
	if p.onRead != nil {
		p.onRead(*h)
	}
	return p.blocks[*h], ctx.Err()
}

func (p *followFixture) open(t *testing.T, init bool, s snapshotSource) *wallet {
	t.Helper()
	w, err := openWallet(observer, p.manifest, p.pin, p.dir, init, s)
	must(t, err)
	t.Cleanup(func() { _ = w.Close() })
	w.peer = p
	return w
}

// Build real application blocks and signed successors with the public
// vector keys. Capture a snapshot before the transfer and claim.
func newFollowFixture(t *testing.T, height int64) *followFixture {
	t.Helper()
	return timedFollowFixture(t, height, 12*time.Second)
}

func timedFollowFixture(t *testing.T, height int64, age time.Duration) *followFixture {
	t.Helper()
	return followTimeline(t, height, age, age > time.Minute)
}

func followTimeline(t *testing.T, height int64, age time.Duration, longHalt bool) *followFixture {
	t.Helper()
	ctx, dir := t.Context(), t.TempDir()
	m := pagedManifest(t)
	binary.LittleEndian.PutUint64(m[36:44], uint64(time.Now().Add(-age).Unix()))
	binary.LittleEndian.PutUint64(m[len(m)-8:], 500)
	p := &followFixture{
		testPeer: &testPeer{tip: height + 1, commits: make(map[int64]*ctypes.ResultCommit)},
		blocks:   make(map[int64]*ctypes.ResultBlock), dir: filepath.Join(dir, "state"),
		manifest: filepath.Join(dir, "manifest.bin"), pin: fmt.Sprintf("%x", sha256.Sum256(m)),
		locked: hex.EncodeToString(m[len(m)-40 : len(m)-8]),
	}
	must(t, os.WriteFile(p.manifest, m, 0600))
	doc, err := qledger.EngineGenesis(m)
	must(t, err)
	p.doc = doc
	chain, err := sm.MakeGenesisState(doc)
	must(t, err)
	chain.Version.Consensus.App = qledger.AppVersion
	raw, err := cmtjson.Marshal(doc)
	must(t, err)
	app, err := qledger.OpenApplication(filepath.Join(dir, "ledger.db"), raw)
	must(t, err)
	defer app.Close()
	params := doc.ConsensusParams.ToProto()
	genesis, err := app.InitChain(ctx, &abci.RequestInitChain{ChainId: doc.ChainID, Time: doc.GenesisTime, InitialHeight: 1,
		AppStateBytes: doc.AppState, Validators: types.TM2PB.ValidatorUpdates(chain.Validators), ConsensusParams: &params})
	must(t, err)
	chain.AppHash, chain.LastResultsHash = genesis.AppHash, sm.TxResultsHash(nil)
	state, _ := app.Store().Tip()
	public, recipientKey := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{35})
	network, recipient := state.NetworkID(), utxo.OwnerID([mldsa65.PublicKeySize]byte(public.Bytes()))
	spent := utxo.Outpoint{TxID: sha256.Sum256(append(append([]byte("QBTC/QNR2/grant\x00"), network[:]...), 0, 0, 0, 0))}
	grant, err := app.Store().Lookup(spent)
	must(t, err)
	p.owner, p.recipient = hex.EncodeToString(grant.Owner[:]), hex.EncodeToString(recipient[:])
	_, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{1})
	spend, err := qledger.SignOne(sk, network, spent, grant, recipient, utxo.AmountFromUint64(8))
	must(t, err)
	claim, err := qclaims.Sign(sk, network, 0, utxo.Amount{}, utxo.AmountFromUint64(10))
	must(t, err)
	transactions := map[int64]types.Txs{2: {spend}, 3: {claim}}
	wantRecipient := "92"
	if height >= 6 {
		// Empty the recipient at 5 and credit a different output at 6.
		id, _, err := qledger.PreviewTransfer(network, 2, spend, []*qledger.Coin{&grant})
		must(t, err)
		coin := qledger.Coin{Value: utxo.AmountFromUint64(92), Owner: recipient, First: 2}
		back, err := qledger.SignOne(recipientKey, network, utxo.Outpoint{TxID: id}, coin, grant.Owner, utxo.AmountFromUint64(1))
		must(t, err)
		id, _, err = qledger.PreviewTransfer(network, 5, back, []*qledger.Coin{&coin})
		must(t, err)
		change := qledger.Coin{Value: utxo.AmountFromUint64(91), Owner: grant.Owner, First: 5}
		again, err := qledger.SignOne(sk, network, utxo.Outpoint{TxID: id}, change, recipient, utxo.AmountFromUint64(1))
		must(t, err)
		transactions[5], transactions[6] = types.Txs{back}, types.Txs{again}
		wantRecipient = "90"
	}
	last := &types.Commit{}
	for h := int64(1); h <= p.tip; h++ {
		b, err := chain.MakeBlock(h, transactions[h], last, nil, doc.Validators[0].Address)
		must(t, err)
		parts, err := b.MakePartSet(types.BlockPartSizeBytes)
		must(t, err)
		delay := 50 * time.Millisecond
		if h == 1 {
			delay = time.Second // Earn enough in block 2 for the claim in block 3.
		} else if h == 2 && longHalt {
			delay = age - 8*time.Second // A long halt after snapshot export.
		}
		signed := walletDecision(t, doc, &b.Header, parts.Header(), b.Time.Add(delay))
		p.blocks[h] = &ctypes.ResultBlock{BlockID: signed.Commit.BlockID, Block: b}
		p.commits[h] = &ctypes.ResultCommit{SignedHeader: signed}
		if h == 2 || h == p.tip {
			path := filepath.Join(dir, fmt.Sprintf("base-%d", h-1))
			pin, err := app.ExportSnapshot(path, &signed)
			must(t, err)
			p.recent = snapshotSource{path: path, pin: hex.EncodeToString(pin[:]), follow: true}
			if h == 2 {
				p.base = p.recent
			}
		}
		if h == p.tip {
			break
		}
		result, err := app.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{
			Hash: b.Hash(), Height: h, Time: b.Time, Txs: b.Txs.ToSliceOfBytes(),
			NextValidatorsHash: b.NextValidatorsHash, ProposerAddress: b.ProposerAddress,
			DecidedLastCommit: sm.BuildLastCommitInfo(b, chain.Validators, doc.InitialHeight),
		})
		must(t, err)
		_, err = app.Commit(ctx, &abci.RequestCommit{})
		must(t, err)
		last = signed.Commit
		chain.LastBlockID, chain.LastBlockHeight, chain.LastBlockTime = last.BlockID, h, b.Time
		chain.LastValidators = chain.Validators
		chain.AppHash, chain.LastResultsHash = result.AppHash, sm.TxResultsHash(result.TxResults)
	}
	totals, err := app.Store().Balances()
	must(t, err)
	if totals[grant.Owner].String() != "1609" || totals[recipient].String() != wantRecipient || len(totals) != 3 {
		t.Fatal("invalid full application scan", totals)
	}
	return p
}

func walletPage(t *testing.T, w *wallet, req request) ownerPage {
	t.Helper()
	result, err := w.execute(t.Context(), req)
	must(t, err)
	return result.(ownerPage)
}

func refusePage(t *testing.T, w *wallet, req request, want error) {
	t.Helper()
	result, err := w.execute(t.Context(), req)
	if !errors.Is(err, want) || result.(ownerPage).Coins != nil {
		t.Fatalf("wanted %v without a page, got %v, %v", want, result, err)
	}
}

func TestFollowPagesAndRestart(t *testing.T) {
	p := newFollowFixture(t, 4)
	w := p.open(t, true, p.base)
	history := request{Method: "discover", Owner: p.owner}
	before := walletPage(t, w, history)
	old, err := json.Marshal(before)
	must(t, err)
	if before.NextCursor == "" || before.TotalAtoms != "1700" || before.Height != 1 || bytes.Contains(old, []byte("base_height")) {
		t.Fatal(before)
	}
	live := request{Method: "discover_live", Owner: p.owner}
	p.tip = 2
	initial := walletPage(t, w, live)
	if initial.NextCursor == "" || initial.NextCursor == before.NextCursor || initial.Historical || p.reads != 0 {
		t.Fatal("historical and live pages must use separate domains even at the same block")
	}
	refusePage(t, w, request{Method: live.Method, Owner: p.owner, Cursor: before.NextCursor}, errRequest)
	refusePage(t, w, request{Method: history.Method, Owner: p.owner, Cursor: initial.NextCursor}, errRequest)
	p.tip = 4
	page := walletPage(t, w, live)
	if page.TotalAtoms != "1609" || page.TotalOutputs != 17 || page.TotalQBTC != "0.000000000000001609" ||
		page.Owner != p.owner || page.BaseHeight != 1 || page.BaseSHA256 != p.base.pin || page.Historical || page.SnapshotSHA256 != "" ||
		page.checkpoint != checkpointOf(&p.commits[4].SignedHeader) || page.ExpiresAt == nil || !page.ExpiresAt.Equal(page.SignedAt.Add(time.Minute)) ||
		len(page.Coins) != 16 || page.NextCursor == "" {
		t.Fatal("invalid live page", page)
	}
	refusePage(t, w, request{Method: live.Method, Owner: p.owner, Cursor: initial.NextCursor}, errRequest)
	refusePage(t, w, request{Method: live.Method, Owner: p.recipient, Cursor: page.NextCursor}, errRequest)
	refusePage(t, w, request{Method: live.Method, Owner: p.owner, AtSuccessor: initial.Successor}, errStale)
	refusePage(t, w, request{Method: live.Method, Owner: p.owner, MinHeight: "4"}, errStale)
	must(t, w.Close())
	// Reopen, then resume the earlier page after the observer advances.
	w = p.open(t, false, p.base)
	p.tip = 5
	tips := p.tips
	continued := request{Method: live.Method, Owner: p.owner, Cursor: page.NextCursor}
	final := walletPage(t, w, continued)
	if final.Offset != 16 || len(final.Coins) != 1 || final.NextCursor != "" || final.checkpoint != page.checkpoint || p.tips != tips {
		t.Fatal("inconsistent resumed page", final)
	}
	found := false
	for _, c := range append(page.Coins, final.Coins...) {
		if c.Atoms == "9" && c.First == "4" && c.Owner == p.owner {
			found = true
		}
	}
	if !found {
		t.Fatal("missing locked claim")
	}
	for owner, amount := range map[string]string{p.recipient: "92", p.locked: "1", strings.Repeat("0", 64): "0"} {
		other := walletPage(t, w, request{Method: live.Method, Owner: owner, AtSuccessor: page.Successor})
		if other.TotalAtoms != amount || other.Coins == nil || other.checkpoint != page.checkpoint ||
			(owner == p.locked && other.Coins[0].First != "500") || (amount == "0" && other.TotalOutputs != 0) {
			t.Fatal(other)
		}
	}
	_, err = w.execute(t.Context(), request{Method: "status"})
	must(t, err)
	refusePage(t, w, continued, errRequest)
	if page := walletPage(t, w, live); page.Height != 4 || page.TotalAtoms != "1609" {
		t.Fatal(page)
	}
	p.tip = 4
	refusePage(t, w, live, errStale)
	after, err := json.Marshal(walletPage(t, w, history))
	must(t, err)
	if !bytes.Equal(old, after) || walletPage(t, w, request{Method: history.Method, Owner: p.owner, Cursor: before.NextCursor}).Offset != 16 {
		t.Fatal("live updates changed an existing historical page")
	}
}

func TestFollowBoundedAdvance(t *testing.T) {
	p := newFollowFixture(t, 130)
	w := p.open(t, true, p.base)
	live := request{Method: "discover_live", Owner: p.owner}
	refusePage(t, w, live, errFollowLag)
	if p.reads != 0 || w.last != nil {
		t.Fatal("read beyond the catch-up limit")
	}
	// The reported tip moves while the first request is executing.
	p.tip = 130
	p.onRead = func(int64) { p.tip = 131 }
	if a := walletPage(t, w, live); a.Height != 129 || p.reads != 128 || p.tips != 2 {
		t.Fatal(a.Height, p.reads, p.tips)
	}
	if b := walletPage(t, w, live); b.Height != 130 || p.reads != 129 || p.tips != 3 {
		t.Fatal(b.Height, p.reads, p.tips)
	}
	must(t, w.Close())
	w = p.open(t, false, p.base)
	refusePage(t, w, live, errFollowLag)
	if p.reads != 129 {
		t.Fatal("oversize replay after restart")
	}
	must(t, w.Close())
	w = p.open(t, false, p.recent)
	if page := walletPage(t, w, live); page.Height != 130 || page.BaseHeight != 130 || p.reads != 129 {
		t.Fatal(page.Height, p.reads)
	}
	must(t, w.Close())
	if old, err := openWallet(observer, p.manifest, p.pin, p.dir, false, p.base); !errors.Is(err, errStale) {
		if old != nil {
			_ = old.Close()
		}
		t.Fatal("historical rollback accepted", err)
	}
}

func TestFollowInterruptedAndRetry(t *testing.T) {
	p := newFollowFixture(t, 4)
	w := p.open(t, true, p.base)
	live := request{Method: "discover_live", Owner: p.owner}
	p.tip = 2
	old := walletPage(t, w, live)
	p.tip = 5
	refusePage(t, w, request{Method: live.Method, Owner: p.owner, AtSuccessor: "malformed"}, errRequest)
	block := p.blocks[3]
	delete(p.blocks, 3)
	refusePage(t, w, live, errUnavailable)
	if w.follow.head.Height != 3 || w.follow.active.signed.Height != 2 || w.last.Height != 2 || len(w.follow.pending) != 2 {
		t.Fatal("expected a private verified prefix only")
	}
	p.blocks[3] = block
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.onRead = func(h int64) {
		if h == 3 {
			cancel()
		}
	}
	if result, err := w.execute(ctx, live); !errors.Is(err, context.Canceled) || result.(ownerPage).Coins != nil {
		t.Fatal("published an interrupted query", err)
	}
	p.onRead = nil
	p.tip = 2
	refusePage(t, w, live, errStale)
	if _, err := w.execute(t.Context(), request{Method: "status"}); !errors.Is(err, errStale) {
		t.Fatal("status accepted an observer rollback behind the private prefix", err)
	}
	prev := walletPage(t, w, request{Method: live.Method, Owner: p.owner, Cursor: old.NextCursor})
	if prev.TotalAtoms != "1700" || prev.checkpoint != old.checkpoint || p.reads != 3 {
		t.Fatal("old live page lost or mixed", prev)
	}
	if pinned := walletPage(t, w, request{Method: live.Method, Owner: p.owner, AtSuccessor: old.Successor}); pinned.checkpoint != old.checkpoint {
		t.Fatal("explicit checkpoint changed during interrupted replay")
	}
	p.tip = 5
	page := walletPage(t, w, live)
	if page.TotalAtoms != "1609" || page.Height != 4 || p.reads != 5 || len(w.follow.pending) != 0 {
		t.Fatal("failed to resume the verified prefix exactly once", page, p.reads)
	}
}

func TestFollowRejectsBadRPC(t *testing.T) {
	p := newFollowFixture(t, 4)
	w := p.open(t, true, p.base)
	live := request{Method: "discover_live", Owner: p.owner}
	restore := p.commits[5]
	for _, invalid := range []*ctypes.ResultCommit{nil, {}, {SignedHeader: types.SignedHeader{Header: restore.Header}}} {
		p.commits[5] = invalid
		refusePage(t, w, live, errUnavailable)
	}
	for _, change := range []func(*types.Header){
		func(h *types.Header) { h.ChainID = "other" },
		func(h *types.Header) { h.Time = time.Now().Add(time.Hour) },
	} {
		h := *restore.Header
		change(&h)
		p.commits[5] = &ctypes.ResultCommit{SignedHeader: signWalletHeader(t, p.doc, &h)}
		if _, err := w.execute(t.Context(), live); err == nil {
			t.Fatal("wrong network or future target accepted")
		}
	}
	p.commits[5] = restore
	real := p.blocks[2]
	bad := *real
	bad.BlockID = p.blocks[3].BlockID
	p.blocks[2] = &bad
	refusePage(t, w, live, errUnavailable)
	bad.BlockID = real.BlockID
	bad.Block = p.blocks[3].Block
	refusePage(t, w, live, errUnavailable)
	p.blocks[2] = real
	c := p.commits[3]
	for _, invalid := range []*ctypes.ResultCommit{nil, {}, p.commits[4]} {
		p.commits[3] = invalid
		if _, err := w.execute(t.Context(), live); err == nil {
			t.Fatal("missing or reordered successor accepted")
		}
	}
	p.commits[3] = c
	if w.last != nil || w.follow.head.Height != 2 || len(w.follow.pending) != 0 {
		t.Fatal("failed replay leaked into wallet state")
	}
	if page := walletPage(t, w, live); page.TotalAtoms != "1609" {
		t.Fatal(page)
	}
}

func TestFollowOldBaseAndPublicationFailure(t *testing.T) {
	p := timedFollowFixture(t, 4, 2*time.Minute)
	w := p.open(t, true, p.base)
	live := request{Method: "discover_live", Owner: p.owner}
	p.tip = 2
	refusePage(t, w, live, errStale)
	if h := walletPage(t, w, request{Method: "discover", Owner: p.owner}); h.Height != 1 || !h.Historical {
		t.Fatal("stale historical base unusable")
	}
	// A formerly valid saved checkpoint expired while the process was down.
	w.last = &p.commits[2].SignedHeader
	refusePage(t, w, request{Method: live.Method, Owner: p.owner, AtSuccessor: checkpointOf(w.last).Successor}, errStale)
	p.tip = 4
	fresh := walletPage(t, w, live)
	if fresh.Height != 3 || fresh.TotalAtoms != "1609" {
		t.Fatal("failed to recover from a stale checkpoint")
	}
	p.tip = 5
	must(t, w.db.Close())
	refusePage(t, w, live, errCheckpoint)
	if !w.failed || w.last.Height != 4 || w.follow.active.signed.Height != 4 {
		t.Fatal("served state after checkpoint failure")
	}
	if result, err := w.execute(t.Context(), live); !errors.Is(err, errCheckpoint) || result != nil {
		t.Fatal("expected a disabled wallet")
	}
	must(t, w.Close())
	w = p.open(t, false, p.base)
	if w.last.Height != 4 || walletPage(t, w, live).Height != 4 {
		t.Fatal("could not recover the durable checkpoint")
	}
}

func TestFollowOptIn(t *testing.T) {
	p := newFollowFixture(t, 3)
	args := []string{"--experimental", "--rpc", observer, "--manifest", p.manifest, "--pin", p.pin, "--state", p.dir, "--follow"}
	req := request{Method: "discover_live", Owner: p.owner}
	data, err := json.Marshal(req)
	must(t, err)
	var output bytes.Buffer
	if err = run(t.Context(), append(args, "--init"), bytes.NewReader(data), &output); err == nil || output.Len() != 0 {
		t.Fatal("accepted --follow without a snapshot")
	}
	if _, err := os.Stat(p.dir); !os.IsNotExist(err) {
		t.Fatal("persisted unusable state")
	}
	disabled := p.base
	disabled.follow = false
	w := p.open(t, true, disabled)
	refusePage(t, w, req, errFollow)
	must(t, w.Close())
	w = p.open(t, false, p.base)
	p.tip = 2
	page := walletPage(t, w, req)
	must(t, w.Close())
	req.AtSuccessor = page.Successor
	data, err = json.Marshal(req)
	must(t, err)
	args = append(args, "--snapshot", p.base.path, "--snapshot-pin", p.base.pin)
	must(t, run(t.Context(), args, bytes.NewReader(data), &output))
	var got ownerPage
	must(t, json.Unmarshal(output.Bytes(), &got))
	if got.Historical || got.BaseHeight != 1 || got.BaseSHA256 != p.base.pin || got.NextCursor != page.NextCursor ||
		got.TotalAtoms != "1700" || got.checkpoint != page.checkpoint || got.ExpiresAt == nil {
		t.Fatal("bad CLI page", got)
	}
}

// Return canonical CometBFT JSON for signed decisions and full blocks
// without binding a port or using a real observer.
func (p *followFixture) RoundTrip(req *http.Request) (*http.Response, error) {
	var envelope struct {
		ID     json.RawMessage
		Method string
		Params struct {
			Height int64 `json:"height,string"`
		}
	}
	if err := json.NewDecoder(req.Body).Decode(&envelope); err != nil {
		return nil, err
	}
	h := envelope.Params.Height
	var reply any
	switch envelope.Method {
	case "block":
		if req.Context().Value(blockKey{}) != true {
			return nil, errRequest
		}
		reply = p.blocks[h]
	case "commit":
		if req.Context().Value(blockKey{}) == true {
			return nil, errRequest
		}
		if h == 0 {
			h = p.tip
		}
		reply = p.commits[h]
	default:
		return nil, errRequest
	}
	data, err := cmtjson.Marshal(reply)
	if err != nil {
		return nil, err
	}
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, envelope.ID, data)
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestFollowHTTP(t *testing.T) {
	p := newFollowFixture(t, 3)
	w := p.open(t, true, p.base)
	peer, err := rpchttp.NewWithClient("http://"+observer, "/websocket", &http.Client{Transport: boundedTransport{p}})
	must(t, err)
	w.peer = peer
	g := newGateway(testHost, w.execute)
	for _, body := range []string{
		`{"method":"discover_live"}`,
		`{"method":"discover_live","owner":"x","height":"100"}`,
		`{"method":"discover_live","owner":"x","points":["x"]}`,
		`{"method":"discover_live","owner":"x","at_successor":"a","at_successor":"b"}`,
		`{"method":"discover","owner":"x","at_successor":"a"}`,
		`{"method":"status","at_successor":"a"}`,
	} {
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, walletRequest(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatal(rec.Code, body)
		}
	}
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, walletRequest(fmt.Sprintf(`{"method":"discover_live","owner":"%s","min_height":"3"}`, p.owner)))
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body)
	}
	var got ownerPage
	must(t, json.Unmarshal(rec.Body.Bytes(), &got))
	if got.TotalAtoms != "1609" || got.Historical || got.Height != 3 || got.ExpiresAt == nil {
		t.Fatal(got)
	}
	r := (&http.Request{}).WithContext(context.WithValue(t.Context(), blockKey{}, true))
	response, err := (boundedTransport{payload(2 << 20)}).RoundTrip(r)
	must(t, err)
	response.Body.Close()
	if _, err = (boundedTransport{payload(2<<20 + 1)}).RoundTrip(r); err == nil {
		t.Fatal("oversize block response accepted")
	}
}

func TestFollowSpendLastAndReceiveAgain(t *testing.T) {
	p := newFollowFixture(t, 6)
	w := p.open(t, true, p.base)
	req := request{Method: "discover_live", Owner: p.recipient}
	p.tip = 5
	credited := walletPage(t, w, req)
	if credited.TotalAtoms != "92" || credited.TotalOutputs != 1 || credited.Coins[0].First != "2" {
		t.Fatal(credited)
	}
	p.tip = 6
	empty := walletPage(t, w, req)
	owner, err := parseHash(p.recipient)
	must(t, err)
	if empty.TotalAtoms != "0" || empty.TotalQBTC != "0" || empty.TotalOutputs != 0 || empty.Coins == nil || len(empty.Coins) != 0 ||
		empty.NextCursor != "" || w.follow.active.owners[owner] != nil {
		t.Fatal("expected empty address", empty)
	}
	p.tip = 7
	again := walletPage(t, w, req)
	if again.TotalAtoms != "90" || again.TotalOutputs != 1 || again.Coins[0].First != "6" || again.Coins[0].Point == credited.Coins[0].Point {
		t.Fatal("unexpected second credit", again)
	}
}

// Signal when the pre-publication context check has observed a completed
// proof or replay. Avoid sleeps to race the database writer.
type publicationGate struct {
	context.Context
	prepared func() bool
	ready    chan struct{}
}

func (g *publicationGate) Err() error {
	err := g.Context.Err()
	if g.ready != nil && g.prepared() {
		close(g.ready)
		g.ready = nil
	}
	return err
}

func cancelPublication(t *testing.T, w *wallet, req request, prepared func() bool) {
	t.Helper()
	held, err := w.db.Begin(true)
	must(t, err)
	defer held.Rollback()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan struct{})
	gate := &publicationGate{ctx, prepared, ready}
	done := make(chan struct{})
	var result any
	var queryErr error
	go func() {
		defer close(done)
		result, queryErr = w.execute(gate, req)
	}()
	select {
	case <-ready:
		cancel()
	case <-done:
		t.Fatal("query bypassed the blocked writer", queryErr)
	case <-time.After(10 * time.Second):
		cancel()
		must(t, held.Rollback())
		<-done
		t.Fatal("query did not reach publication")
	}
	must(t, held.Rollback())
	<-done
	if !errors.Is(queryErr, context.Canceled) {
		t.Fatal("ignored cancellation during publication", queryErr)
	}
	if page, ok := result.(ownerPage); result != nil && (!ok || page.Coins != nil || page.Height != 0 || page.TotalAtoms != "") {
		t.Fatal("returned an expired result", result)
	}
}

func TestFollowCanceledPublication(t *testing.T) {
	p := newFollowFixture(t, 3)
	w := p.open(t, true, p.base)
	p.tip = 3
	req := request{Method: "discover_live", Owner: p.owner}
	cancelPublication(t, w, req, func() bool { return w.follow.head.Height > w.follow.active.signed.Height })
	if w.last == nil || w.last.Height != 3 || w.follow.active.signed.Height != 3 || len(w.follow.pending) != 0 {
		t.Fatal("durable and published state diverged")
	}
	must(t, w.Close())
	w = p.open(t, false, p.base)
	if w.last == nil || w.last.Height != 3 {
		t.Fatal("lost the committed checkpoint")
	}
	p.tip = 2
	refusePage(t, w, req, errStale)
	p.tip = 3
	if page := walletPage(t, w, req); page.Height != 2 || page.TotalAtoms != "1600" {
		t.Fatal("wrong recovered page", page)
	}
}

type publicationPeer struct {
	*testPeer
	seen   bool
	cancel context.CancelFunc
}

func (p *publicationPeer) Commit(ctx context.Context, h *int64) (*ctypes.ResultCommit, error) {
	p.seen = true
	return p.testPeer.Commit(ctx, h)
}

func (p *publicationPeer) BroadcastTxSync(ctx context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	if p.cancel != nil {
		p.cancel()
	}
	return p.testPeer.BroadcastTxSync(ctx, tx)
}

func TestWalletCanceledPublication(t *testing.T) {
	for _, method := range []string{"status", "coins", "submit"} {
		t.Run(method, func(t *testing.T) {
			c := newClient(t)
			p := &publicationPeer{testPeer: c.peer}
			c.wallet.peer = p
			req := request{Method: method}
			switch method {
			case "coins":
				req.Points = []string{hex.EncodeToString(p.query.Response.Key[:32]) + ":0"}
			case "submit":
				req.SignedTx = base64.StdEncoding.EncodeToString(p.tx.Tx)
			}
			cancelPublication(t, c.wallet, req, func() bool { return p.seen })
			if c.last == nil || c.last.Height != 3 || len(p.sent) != 0 {
				t.Fatal("lost checkpoint or broadcast an expired preview")
			}
			must(t, c.Close())
			w, err := openWallet(observer, c.file, c.pin, c.dir, false, snapshotSource{})
			must(t, err)
			defer w.Close()
			if w.last == nil || w.last.Height != 3 {
				t.Fatal("did not persist checkpoint")
			}
		})
	}
	t.Run("sent", func(t *testing.T) {
		c := newClient(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := &publicationPeer{testPeer: c.peer, cancel: cancel}
		c.wallet.peer = p
		reply, err := c.execute(ctx, request{Method: "submit", SignedTx: base64.StdEncoding.EncodeToString(p.tx.Tx)})
		must(t, err)
		if reply.(submission).Admission != "unknown" || len(p.sent) != 1 || ctx.Err() == nil {
			t.Fatal("incorrect post-send cancellation", reply)
		}
	})
}

func TestFollowRetainSavedCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cut    int64
		status bool
	}{{"reopen", 5, false}, {"reopenWithPendingSpends", 6, false}, {"statusAtHead", 6, true}} {
		t.Run(tc.name, func(t *testing.T) {
			p := newFollowFixture(t, 6)
			w := p.open(t, true, p.base)
			req := request{Method: "discover_live", Owner: p.owner}
			interrupt := func(height int64) {
				block := p.blocks[height]
				delete(p.blocks, height)
				p.tip = 7
				refusePage(t, w, req, errUnavailable)
				p.blocks[height] = block
			}
			var cursor string
			if tc.status {
				interrupt(4)
				p.tip = 4
				_, err := w.execute(t.Context(), request{Method: "status"})
				must(t, err)
			} else {
				p.tip = 4
				cursor = walletPage(t, w, req).NextCursor
				if cursor == "" {
					t.Fatal("expected a saved continuation")
				}
				must(t, w.Close())
				w = p.open(t, false, p.base)
			}
			if w.last.Height != 4 || w.follow.active.signed.Height != 2 {
				t.Fatal("expected a saved checkpoint ahead of the index")
			}
			interrupt(tc.cut)
			if w.last.Height != 4 || w.follow.active.signed.Height != 4 || w.follow.head.Height != tc.cut {
				t.Fatal("lost the durable checkpoint on the way to a newer target")
			}
			reads := p.reads
			old := checkpointOf(&p.commits[4].SignedHeader)
			if cursor == "" {
				cursor = walletPage(t, w, request{Method: req.Method, Owner: p.owner, AtSuccessor: old.Successor}).NextCursor
			}
			continued := request{Method: req.Method, Owner: p.owner, Cursor: cursor}
			last := walletPage(t, w, continued)
			recipient := walletPage(t, w, request{Method: req.Method, Owner: p.recipient, AtSuccessor: old.Successor})
			if last.checkpoint != old || last.Offset != 16 || len(last.Coins) != 1 || last.TotalAtoms != "1609" ||
				recipient.checkpoint != old || recipient.TotalAtoms != "92" || p.reads != reads {
				t.Fatal("saved pages mixed with newer spends")
			}
			latest := walletPage(t, w, req)
			if latest.Height != 6 || latest.NextCursor == cursor || latest.TotalAtoms != "1609" || p.reads != reads+int(7-tc.cut) {
				t.Fatal("incorrect retry or replayed a verified prefix", latest)
			}
			refusePage(t, w, continued, errRequest)
			continued.Cursor = latest.NextCursor
			if tail := walletPage(t, w, continued); tail.checkpoint != latest.checkpoint || tail.Offset != 16 || tail.NextCursor != "" {
				t.Fatal("wrong new page", tail)
			}
			if paid := walletPage(t, w, request{Method: req.Method, Owner: p.recipient, AtSuccessor: latest.Successor}); paid.TotalAtoms != "90" || paid.Coins[0].First != "6" {
				t.Fatal("missing second credit", paid)
			}
		})
	}
}
