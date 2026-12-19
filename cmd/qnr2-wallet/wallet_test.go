package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cbytes "github.com/cometbft/cometbft/libs/bytes"
	crypto "github.com/cometbft/cometbft/proto/tendermint/crypto"
	rpc "github.com/cometbft/cometbft/rpc/client"
	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
	"github.com/qubitcdev-code/QBTC/internal/qtree"
	bolt "go.etcd.io/bbolt"
)

const observer = "127.0.0.1:28665"

type testPeer struct {
	tip     int64
	commits map[int64]*ctypes.ResultCommit
	query   *ctypes.ResultABCIQuery
	tx      *ctypes.ResultTx
	ack     *ctypes.ResultBroadcastTx
	sent    []types.Tx
}

func (p *testPeer) Commit(_ context.Context, h *int64) (*ctypes.ResultCommit, error) {
	if h == nil {
		return p.commits[p.tip], nil
	}
	return p.commits[*h], nil
}
func (p *testPeer) Tx(_ context.Context, hash []byte, prove bool) (*ctypes.ResultTx, error) {
	if !prove || !bytes.Equal(p.tx.Hash, hash) {
		return nil, errUnavailable
	}
	return p.tx, nil
}
func (p *testPeer) ABCIQueryWithOptions(_ context.Context, path string, key cbytes.HexBytes, opts rpc.ABCIQueryOptions) (*ctypes.ResultABCIQuery, error) {
	if !opts.Prove || opts.Height != 0 || path != qledger.UTXOPath || !bytes.Equal(p.query.Response.Key, key) {
		return nil, errUnavailable
	}
	return p.query, nil
}
func (p *testPeer) BroadcastTxSync(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	p.sent = append(p.sent, tx)
	if p.ack == nil {
		return nil, context.DeadlineExceeded
	}
	return p.ack, nil
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type testClient struct {
	*wallet
	peer           *testPeer
	pin, file, dir string
}

func walletManifest(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../docs/protocol/testdata/native-v1/vectors.json")
	must(t, err)
	var v struct{ Manifest string }
	must(t, json.Unmarshal(raw, &v))
	m, err := hex.DecodeString(v.Manifest)
	must(t, err)
	copy(m, "QNR2")
	return m
}

func signWalletHeader(t *testing.T, doc *types.GenesisDoc, header *types.Header) types.SignedHeader {
	t.Helper()
	return walletDecision(t, doc, header, header.LastBlockID.PartSetHeader, header.Time)
}

func walletDecision(t *testing.T, doc *types.GenesisDoc, header *types.Header, parts types.PartSetHeader, voteTime time.Time) types.SignedHeader {
	t.Helper()
	parent := types.BlockID{Hash: header.Hash(), PartSetHeader: parts}
	c := &types.Commit{Height: header.Height, BlockID: parent, Signatures: make([]types.CommitSig, 4)}
	for j := range 4 {
		seed := [ml.SeedSize]byte{byte(11 + j)}
		key, err := ml.GenPrivKeyFromSeed(seed[:])
		must(t, err)
		for i, v := range doc.Validators {
			if bytes.Equal(v.Address, key.PubKey().Address()) {
				c.Signatures[i] = types.CommitSig{BlockIDFlag: types.BlockIDFlagCommit, Timestamp: voteTime, ValidatorAddress: v.Address}
				c.Signatures[i].Signature, err = key.Sign(c.VoteSignBytes(doc.ChainID, int32(i)))
				must(t, err)
			}
		}
	}
	return types.SignedHeader{Header: header, Commit: c}
}

// Sign synthetic headers with public test keys. No node, private network
// state or host timestamps are read from a running blockchain.
func newClient(t *testing.T) *testClient {
	t.Helper()
	path := t.TempDir()
	m := walletManifest(t)
	file := filepath.Join(path, "manifest.bin")
	dir := filepath.Join(path, "state")
	pin := fmt.Sprintf("%x", sha256.Sum256(m))
	must(t, os.WriteFile(file, m, 0600))
	w, err := openWallet(observer, file, pin, dir, true, snapshotSource{})
	must(t, err)
	t.Cleanup(func() { _ = w.Close() })
	doc, err := qledger.EngineGenesis(m)
	must(t, err)
	chain, err := sm.MakeGenesisState(doc)
	must(t, err)
	chain.Version.Consensus.App = qledger.AppVersion

	pk, sk := mldsa65.NewKeyFromSeed(&[32]byte{35})
	owner := utxo.OwnerID([mldsa65.PublicKeySize]byte(pk.Bytes()))
	point := utxo.Outpoint{TxID: utxo.Hash{22}}
	points, err := qledger.EncodePoints([]utxo.Outpoint{point})
	must(t, err)
	key := append([]byte{'C'}, points...)
	value := make([]byte, 57)
	value[0], value[16], value[49] = 100, utxo.ConditionMLDSA65, 1
	copy(value[17:], owner[:])
	var root [32]byte
	var proof []byte
	db, err := bolt.Open(filepath.Join(path, "coins"), 0600, nil)
	must(t, err)
	must(t, db.Update(func(tx *bolt.Tx) error {
		var e error
		root, e = qtree.Apply(tx, map[string][]byte{string(key): value})
		if e != nil {
			return e
		}
		_, proof, e = qtree.Prove(tx, key)
		return e
	}))
	must(t, db.Close())
	p := &testPeer{tip: 3, commits: make(map[int64]*ctypes.ResultCommit)}
	p.query = &ctypes.ResultABCIQuery{Response: abci.ResponseQuery{
		Key: points, Height: 2, Value: append([]byte{1}, value...),
		ProofOps: &crypto.ProofOps{Ops: []crypto.ProofOp{{Type: "qnr2:utxo:v1", Key: key, Data: proof}}},
	}}
	coin := qledger.Coin{Value: utxo.AmountFromUint64(100), Owner: owner, First: 1}
	signed, err := qledger.SignOne(sk, w.network, point, coin, owner, utxo.AmountFromUint64(1))
	must(t, err)
	txs := types.Txs{signed}
	p.tx = &ctypes.ResultTx{Height: 3, Tx: signed, Hash: txs[0].Hash(), Proof: txs.Proof(0)}
	now := time.Now().UTC().Truncate(time.Second)
	parent := types.BlockID{Hash: make([]byte, 32), PartSetHeader: types.PartSetHeader{Total: 1, Hash: make([]byte, 32)}}
	for h := int64(3); h <= 5; h++ {
		header := &types.Header{Version: chain.Version.Consensus, ChainID: doc.ChainID, Height: h, Time: now.Add(time.Duration(h-5) * time.Second), LastBlockID: parent,
			ValidatorsHash: chain.Validators.Hash(), NextValidatorsHash: chain.Validators.Hash(), ConsensusHash: chain.ConsensusParams.Hash(),
			AppHash: root[:], LastResultsHash: sm.TxResultsHash([]*abci.ExecTxResult{{}}), DataHash: txs.Hash(),
			LastCommitHash: make([]byte, 32), EvidenceHash: make([]byte, 32), ProposerAddress: doc.Validators[0].Address}
		sh := signWalletHeader(t, doc, header)
		parent = sh.Commit.BlockID
		must(t, w.light.VerifyHeader(h, &sh))
		p.commits[h] = &ctypes.ResultCommit{SignedHeader: sh}
	}
	w.peer = p
	return &testClient{w, p, pin, file, dir}
}

func TestWalletSubmission(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	req := request{Method: "submit", SignedTx: base64.StdEncoding.EncodeToString(c.peer.tx.Tx)}
	altered := bytes.Clone(c.peer.tx.Tx)
	altered[len(altered)-1] ^= 1
	if _, err := c.execute(ctx, request{Method: "submit", SignedTx: base64.StdEncoding.EncodeToString(altered)}); err == nil {
		t.Fatal("changed signature")
	}
	c.peer.query.Response.Value[1] ^= 1
	if _, err := c.execute(ctx, req); err == nil || len(c.peer.sent) != 0 || c.last != nil {
		t.Fatal("unverified broadcast")
	}
	c.peer.query.Response.Value[1] ^= 1
	for i, test := range []struct {
		ack  *ctypes.ResultBroadcastTx
		want string
	}{
		{nil, "unknown"}, {&ctypes.ResultBroadcastTx{Hash: []byte{1}}, "unknown"},
		{&ctypes.ResultBroadcastTx{Hash: c.peer.tx.Hash, Code: 1}, "rejected"},
		{&ctypes.ResultBroadcastTx{Hash: c.peer.tx.Hash}, "admitted"},
	} {
		c.peer.ack = test.ack
		reply, err := c.execute(ctx, req)
		must(t, err)
		got := reply.(submission)
		if len(c.peer.sent) != i+1 || !bytes.Equal(c.peer.sent[i], c.peer.tx.Tx) || got.Admission != test.want || got.Hash != hex.EncodeToString(c.peer.tx.Hash) || got.Fee != "1" || got.Height != 2 {
			t.Fatalf("incorrect admission: %+v", got)
		}
	}
}

func TestReceiptAndPersistedHeight(t *testing.T) {
	c := newClient(t)
	ctx := t.Context()
	history := request{Method: "receipt", Hash: hex.EncodeToString(c.peer.tx.Hash)}
	if _, err := c.execute(ctx, history); err != nil || c.last != nil {
		t.Fatal("historical lookup moved checkpoint", err)
	}
	c.peer.tip = 5
	_, err := c.execute(ctx, request{Method: "status", MinHeight: "4"})
	must(t, err)
	must(t, c.Close())
	w, err := openWallet(observer, c.file, c.pin, c.dir, false, snapshotSource{})
	must(t, err)
	defer w.Close()
	w.peer = c.peer
	if w.last == nil || w.last.Height != 5 {
		t.Fatal("lost checkpoint")
	}
	got, err := w.execute(ctx, history)
	must(t, err)
	if r := got.(receipt); r.Height != 3 || !r.Confirmed || w.last.Height != 5 {
		t.Fatal("incorrect historical lookup")
	}
	c.peer.tip = 3
	if _, err := w.execute(ctx, request{Method: "status"}); !errors.Is(err, errStale) {
		t.Fatal("accepted rollback", err)
	}
	c.peer.tx.TxResult.Code = 1
	if _, err := w.execute(ctx, history); !errors.Is(err, errUnavailable) {
		t.Fatal("accepted altered receipt", err)
	}
	must(t, w.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(checkpointBucket).Put(checkpointKey, []byte("{}")) }))
	must(t, w.Close())
	if _, err = openWallet(observer, c.file, c.pin, c.dir, false, snapshotSource{}); !errors.Is(err, errCheckpoint) {
		t.Fatal("accepted damaged checkpoint", err)
	}
}

func TestWalletPersistenceFailure(t *testing.T) {
	c := newClient(t)
	must(t, c.Close())
	for range 2 {
		if _, err := c.execute(t.Context(), request{Method: "status"}); !errors.Is(err, errCheckpoint) || !c.failed || c.last != nil {
			t.Fatal("served after persistence failure", err)
		}
	}
	if _, err := openWallet(observer, c.file, c.pin, c.dir, true, snapshotSource{}); err == nil {
		t.Fatal("reinitialized state")
	}
	if _, err := openWallet(observer, c.file, c.pin, c.dir+"-missing", false, snapshotSource{}); err == nil {
		t.Fatal("recreated state")
	}
	wrong := c.dir + "-wrong"
	if _, err := openWallet(observer, c.file, strings.ToUpper(c.pin), wrong, true, snapshotSource{}); err == nil {
		t.Fatal("accepted wrong pin")
	}
	if _, err := os.Stat(wrong); !os.IsNotExist(err) {
		t.Fatal("created state with unverified manifest")
	}
	data, err := os.ReadFile(c.file)
	must(t, err)
	data[10] ^= 1
	must(t, os.WriteFile(c.file, data, 0600))
	if _, err := openWallet(observer, c.file, fmt.Sprintf("%x", sha256.Sum256(data)), c.dir, false, snapshotSource{}); !errors.Is(err, errCheckpoint) {
		t.Fatal("reopened state for different network", err)
	}
}

func TestFreshCheckpoint(t *testing.T) {
	c := newClient(t)
	prev := &c.peer.commits[3].SignedHeader
	next := c.peer.commits[4].SignedHeader
	now := next.Time
	must(t, fresh(prev, &next, 3, now.Add(time.Minute)))
	must(t, fresh(prev, &next, 3, now.Add(-5*time.Second)))
	for _, delta := range []time.Duration{time.Minute + 1, -5*time.Second - 1} {
		if fresh(nil, &next, 1, now.Add(delta)) == nil {
			t.Fatal("accepted stale time")
		}
	}
	if fresh(prev, &next, 4, now) == nil {
		t.Fatal("ignored minimum height")
	}
	next.LastBlockID = types.BlockID{}
	if fresh(prev, &next, 1, now) == nil {
		t.Fatal("bad parent")
	}
	next.Height = prev.Height
	if fresh(prev, &next, 1, now) == nil {
		t.Fatal("conflicting checkpoint")
	}
	next.Height = prev.Height + 2
	next.Time = prev.Time
	if fresh(prev, &next, 1, now) == nil {
		t.Fatal("regressed time")
	}
}

func TestAmountsAndPoints(t *testing.T) {
	owner := strings.Repeat("ab", 32)
	name := owner + ":0"
	for _, names := range [][]string{nil, {name, name}, {owner}, {owner + ":00"}, {owner + ":4294967296"}, {owner + ":+1"}, {strings.ToUpper(name)}, {owner + ":1:2"}} {
		if _, err := parsePoints(names); err == nil {
			t.Fatal("accepted invalid point", names)
		}
	}
	names := []string{name, owner + ":1", owner + ":2"}
	_, err := parsePoints(names)
	must(t, err)
	id, err := parseHash(owner)
	must(t, err)
	amount, err := utxo.ParseQBTC("100")
	must(t, err)
	coins := []*qledger.Coin{{Owner: id, Value: amount, First: 1}, nil, {Owner: utxo.Hash{1}, Value: utxo.AmountFromUint64(1), First: 2}}
	balance, err := amounts(names, owner, coins)
	must(t, err)
	if balance.KnownAtoms != "100000000000000000000" || balance.KnownQBTC != "100" || balance.Coins[1].Present || balance.Coins[2].Atoms != "1" {
		t.Fatal(balance)
	}
	for _, text := range []string{"0", "+1", "01", "-1", "9223372036854775808"} {
		w := wallet{busy: make(chan struct{}, 1)}
		if _, err := w.execute(t.Context(), request{Method: "status", MinHeight: text}); !errors.Is(err, errRequest) {
			t.Fatal("invalid minimum height", err)
		}
	}
}

type payload int

func (n payload) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", int(n))))}, nil
}

func TestWalletTransport(t *testing.T) {
	for _, address := range []string{"127.0.0.1:0", "http://127.0.0.1:80", "localhost:80", "192.168.1.12:08", "1.1.1.1:80", "[::1]:80", "0.0.0.0:80"} {
		if _, err := connect(address); err == nil {
			t.Fatal(address)
		}
	}
	for _, address := range []string{observer, "172.29.204.14:28665"} {
		_, err := connect(address)
		must(t, err)
	}
	if _, err := (boundedTransport{payload(1<<20 + 1)}).RoundTrip(&http.Request{}); err == nil {
		t.Fatal("accepted oversized response")
	}
	r, err := (boundedTransport{payload(1 << 20)}).RoundTrip(&http.Request{})
	must(t, err)
	r.Body.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := readUntil(ctx, func() (*int, error) { return nil, nil }); err == nil {
		t.Fatal("ignored read cancellation")
	}
}

// Use the real JSON-RPC codec and a process-local transport. Every case
// must result in exactly one call even when the reply is ambiguous.
type replyTransport struct {
	status int
	body   string
	calls  int
}

func (r *replyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls++
	var envelope struct {
		ID     json.RawMessage
		Method string
	}
	if json.NewDecoder(req.Body).Decode(&envelope) != nil || envelope.Method != "broadcast_tx_sync" {
		return nil, errRequest
	}
	data := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, envelope.ID, r.body)
	return &http.Response{StatusCode: r.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(data))}, nil
}

type broadcastPeer struct {
	*testPeer
	transport upstream
}

func (p broadcastPeer) BroadcastTxSync(ctx context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	return p.transport.BroadcastTxSync(ctx, tx)
}

func TestAmbiguousAdmissionFields(t *testing.T) {
	for _, data := range []string{
		`{"result":{"code":0},"RESULT":{}}`,
		`{"Result":{},"result":{"code":0}}`,
		`{"result":{"code":0,"Code":1}}`,
		`{"result":{"code":0},"result":{"code":1}}`,
		`{"result":{"code":0}}{}`,
	} {
		if explicitCode([]byte(data)) {
			t.Fatal("ambiguous admission", data)
		}
	}
}

func TestExplicitAdmission(t *testing.T) {
	c := newClient(t)
	req := request{Method: "submit", SignedTx: base64.StdEncoding.EncodeToString(c.peer.tx.Tx)}
	for _, test := range []struct {
		status      int
		field, want string
	}{
		{200, "", "unknown"}, {200, `"code":null,`, "unknown"},
		{200, `"code":0,"code":0,`, "unknown"},
		{200, `"Code":0,`, "unknown"}, {500, `"code":0,`, "unknown"},
		{200, `"code":1,`, "rejected"}, {200, `"code":0,`, "admitted"},
	} {
		tr := &replyTransport{status: test.status, body: fmt.Sprintf(`{%s"hash":"%X"}`, test.field, []byte(c.peer.tx.Hash))}
		peer, err := rpchttp.NewWithClient("http://"+observer, "/websocket", &http.Client{Transport: boundedTransport{tr}})
		must(t, err)
		c.wallet.peer = broadcastPeer{c.peer, peer}
		result, err := c.execute(t.Context(), req)
		must(t, err)
		if tr.calls != 1 || result.(submission).Admission != test.want {
			t.Fatal("wrong admission", test, result, tr.calls)
		}
	}
}
