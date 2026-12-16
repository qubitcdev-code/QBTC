//go:build devnet_integration

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	rpc "github.com/cometbft/cometbft/rpc/client"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

const (
	probeOutput = "/out"
	grantAtoms  = "100000000000000000000"
	changeAtoms = "99999999999999999991"
)

type probeReport struct {
	Chain       string `json:"chain"`
	Height      int64  `json:"height"`
	AppHash     string `json:"app_hash"`
	ResultsHash string `json:"results_hash"`
	Successor   string `json:"successor"`
	TxHash      string `json:"tx_hash"`
	BodyID      string `json:"body_id"`
	Index       uint32 `json:"index"`
	Grant       string `json:"grant_atoms"`
	Fee         string `json:"fee_atoms"`
	Slot0       string `json:"slot0_atoms"`
	Slot1       string `json:"slot1_atoms"`
	Checkpoint  int64  `json:"checkpoint_height"`
}

// Retry only initial readiness. In particular, an ambiguous submission must
// never be retried by this client.
func probePOST(t *testing.T, req request, out any, rejection string) {
	t.Helper()
	payload, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		Timeout:       25 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:28700/qnr2/v1/wallet", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(r)
		if req.Method == "status" && rejection == "" && ctx.Err() == nil && (err != nil || resp.StatusCode == 422) {
			if resp != nil {
				resp.Body.Close()
			}
			time.Sleep(250 * time.Millisecond)
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", req.Method, err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
		if err != nil || len(raw) > 65536 || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: invalid HTTP response", req.Method)
		}
		var failure struct {
			Error string `json:"error"`
		}
		if rejection != "" {
			if resp.StatusCode != 422 || json.Unmarshal(raw, &failure) != nil || failure.Error != rejection {
				t.Fatalf("%s: expected HTTP 422 (%s), got %d (%s)", req.Method, rejection, resp.StatusCode, failure.Error)
			}
		} else if resp.StatusCode != 200 || json.Unmarshal(raw, out) != nil {
			_ = json.Unmarshal(raw, &failure)
			t.Fatalf("%s: unexpected response %d (%s)", req.Method, resp.StatusCode, failure.Error)
		}
		return
	}
}

func probeCoins(t *testing.T, chain string, minimum int64, owner, atoms, qbtc string, expected []coinResult) int64 {
	t.Helper()
	req := request{Method: "coins", Owner: owner, MinHeight: strconv.FormatInt(minimum, 10)}
	for _, c := range expected {
		req.Points = append(req.Points, c.Point)
	}
	var got snapshot
	probePOST(t, req, &got, "")
	if got.Chain != chain || got.Height < minimum || got.Owner != owner || got.KnownAtoms != atoms || got.KnownQBTC != qbtc || !slices.Equal(got.Coins, expected) {
		t.Fatalf("unexpected verified coin snapshot: %+v", got)
	}
	return got.Height
}

// Sign the grant offline with an explicit change output. The single grant
// ends in the manifest's amount, owner and first height. QNR2 inserts the
// condition byte after the amount when committing to the previous coin.
func probeSign(t *testing.T, manifest, body []byte, network, owner utxo.Hash, height int64) []byte {
	t.Helper()
	seed, err := os.ReadFile("/keys/slot0.seed")
	if err != nil || len(seed) != mldsa65.SeedSize {
		t.Fatal("missing test signing seed")
	}
	pk, sk := mldsa65.NewKeyFromSeed((*[mldsa65.SeedSize]byte)(seed))
	clear(seed)
	var witness utxo.Witness
	pk.Pack(&witness.PublicKey)
	if utxo.OwnerID(witness.PublicKey) != owner {
		t.Fatal("unexpected test wallet owner")
	}
	input := manifest[len(manifest)-56:]
	preimage := append([]byte("QBTC/QNR2/spend\x00"), body...)
	preimage = append(preimage, 0, 0, 0, 0) // input index
	preimage = append(preimage, input[:16]...)
	preimage = append(preimage, utxo.ConditionMLDSA65)
	digest := sha256.Sum256(append(preimage, input[16:]...))
	if err := mldsa65.SignTo(sk, digest[:], []byte("QBTC/QNR2"), false, witness.Signature[:]); err != nil {
		t.Fatal(err)
	}
	raw := append(append(body, witness.PublicKey[:]...), witness.Signature[:]...)
	value, err := utxo.ParseQBTC("100")
	if err != nil {
		t.Fatal(err)
	}
	_, fee, err := qledger.PreviewTransfer(network, height, raw, []*qledger.Coin{{Owner: owner, Value: value, First: 1}})
	if err != nil || fee.String() != "1" {
		t.Fatalf("invalid offline transfer: %v", err)
	}
	return raw
}

type probeHeaders struct {
	Current   types.SignedHeader `json:"current"`
	Successor types.SignedHeader `json:"successor"`
}

func probeRead(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		t.Fatalf("cannot read bounded public evidence %s: %v", path, err)
	}
	return data
}

func probeSave(t *testing.T, name string, value any) {
	t.Helper()
	raw, err := cmtjson.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(probeOutput, name), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func probePeer(t *testing.T, node int) upstream {
	t.Helper()
	peer, err := connect(fmt.Sprintf("172.29.204.%d:%d", 10+node, 28657+2*node))
	if err != nil {
		t.Fatal(err)
	}
	return peer
}

// Compact validators have no transaction index. Verify one public observer
// proof against the independently requested H and H+1 commits of each peer.
func probeReceipts(t *testing.T, light *qledger.Light, report probeReport, body []byte, phase, dir string) {
	t.Helper()
	hash, err := parseHash(report.TxHash)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var tx ctypes.ResultTx
	if phase == "offline" {
		if err := cmtjson.Unmarshal(probeRead(t, filepath.Join(dir, "tx.json")), &tx); err != nil {
			t.Fatal(err)
		}
	} else {
		observer := probePeer(t, 4)
		proof, err := readUntil(ctx, func() (*ctypes.ResultTx, error) { return observer.Tx(ctx, hash[:], true) })
		if err != nil {
			t.Fatal(err)
		}
		tx = *proof
	}
	if tx.Height != report.Height || tx.Index != report.Index || tx.Proof.Proof.Total != 1 ||
		len(tx.Tx) != len(body)+mldsa65.PublicKeySize+mldsa65.SignatureSize || !bytes.HasPrefix(tx.Tx, body) {
		t.Fatalf("unexpected observer transaction at height %d", report.Height)
	}
	start := 0
	if phase == "first" {
		start = 4
	}
	var headers [5]probeHeaders
	for node := start; node < len(headers); node++ {
		pair := &headers[node]
		if phase == "offline" {
			path := filepath.Join(dir, fmt.Sprintf("node%d.json", node))
			if err := cmtjson.Unmarshal(probeRead(t, path), pair); err != nil {
				t.Fatal(err)
			}
		} else {
			peer := probePeer(t, node)
			get := func(h int64) types.SignedHeader {
				result, err := readUntil(ctx, func() (*ctypes.ResultCommit, error) { return peer.Commit(ctx, &h) })
				if err != nil {
					t.Fatalf("node %d: commit %d: %v", node, h, err)
				}
				return result.SignedHeader
			}
			pair.Current, pair.Successor = get(report.Height), get(report.Height+1)
		}
		next := &pair.Successor
		if err := light.VerifyReceipt(hash, &tx, &pair.Current, next); err != nil {
			t.Fatalf("node %d: receipt verification: %v", node, err)
		}
		if next.ChainID != report.Chain || hex.EncodeToString(next.AppHash) != report.AppHash ||
			hex.EncodeToString(next.LastResultsHash) != report.ResultsHash || hex.EncodeToString(next.Commit.BlockID.Hash) != report.Successor {
			t.Fatalf("node %d: receipt roots differ at height %d", node, report.Height)
		}
	}
	if phase == "check" {
		probeSave(t, "tx.json", &tx)
		for i := range headers {
			probeSave(t, fmt.Sprintf("node%d.json", i), &headers[i])
		}
	}
}

type probeCoinProof struct {
	Response  abci.ResponseQuery `json:"response"`
	Successor types.SignedHeader `json:"successor"`
}

// Keep the spent grant, both outputs and a never-created output under one
// public state root. Replay uses the same ordered request and pinned chain.
func probeCoinSnapshot(t *testing.T, light *qledger.Light, report probeReport, payment utxo.Body, phase, dir string) {
	t.Helper()
	id, err := parseHash(report.BodyID)
	if err != nil {
		t.Fatal(err)
	}
	points := []utxo.Outpoint{payment.Inputs[0], {TxID: id}, {TxID: id, Index: 1}, {TxID: id, Index: 2}}
	var proof probeCoinProof
	minimum := max(report.Checkpoint, report.Height)
	if phase == "offline" {
		if err := cmtjson.Unmarshal(probeRead(t, filepath.Join(dir, "coins.json")), &proof); err != nil {
			t.Fatal(err)
		}
	} else {
		raw, err := qledger.EncodePoints(points)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()
		peer := probePeer(t, 4)
		result, err := peer.ABCIQueryWithOptions(ctx, qledger.UTXOPath, raw, rpc.ABCIQueryOptions{Prove: true})
		if err != nil || result == nil || result.Response.Code != 0 || result.Response.Height < minimum || result.Response.Height == math.MaxInt64 {
			t.Fatalf("observer snapshot unavailable at or above %d: %v", minimum, err)
		}
		proof.Response = result.Response
		h := proof.Response.Height + 1
		signed, err := readUntil(ctx, func() (*ctypes.ResultCommit, error) { return peer.Commit(ctx, &h) })
		if err != nil {
			t.Fatal(err)
		}
		proof.Successor = signed.SignedHeader
	}
	h, next := proof.Response.Height, &proof.Successor
	if h < minimum {
		t.Fatalf("stale observer snapshot %d below checkpoint %d", h, minimum)
	}
	coins, err := light.VerifyCoins(points, &proof.Response, next)
	if err != nil {
		t.Fatalf("observer snapshot at %d: %v", h, err)
	}
	if next.ChainID != report.Chain ||
		(h == report.Height && (hex.EncodeToString(next.Commit.BlockID.Hash) != report.Successor || hex.EncodeToString(next.AppHash) != report.AppHash)) ||
		(h == report.Height+1 && hex.EncodeToString(next.LastBlockID.Hash) != report.Successor) {
		t.Fatal("observer snapshot does not match the receipt chain")
	}
	if len(coins) != 4 || coins[0] != nil || coins[3] != nil {
		t.Fatal("expected both the spent grant and missing output to be absent")
	}
	for i, output := range payment.Outputs {
		want := qledger.Coin{Value: output.Amount, Owner: output.OwnerID, First: report.Height}
		if coins[i+1] == nil || *coins[i+1] != want {
			t.Fatalf("unexpected output %d at snapshot height %d", i, h)
		}
	}
	if phase == "check" {
		probeSave(t, "coins.json", &proof)
	}
}

func TestWalletDocker(t *testing.T) {
	phase := os.Getenv("QBTC_WALLET_PHASE")
	if phase != "first" && phase != "reopen" && phase != "check" && phase != "offline" {
		t.Skip("requires the isolated QNR2 wallet network")
	}
	dir, manifestPath := probeOutput, "/keys/manifest.bin"
	if phase == "offline" {
		if path := os.Getenv("QBTC_WALLET_EVIDENCE"); path != "" {
			if !filepath.IsAbs(path) {
				t.Fatal("QBTC_WALLET_EVIDENCE must be absolute")
			}
			dir = path
		}
		manifestPath = filepath.Join(dir, "manifest.bin")
	}
	reportPath := filepath.Join(dir, "report.json")
	manifest := probeRead(t, manifestPath)
	if os.Getenv("QBTC_WALLET_PIN") != fmt.Sprintf("%x", sha256.Sum256(manifest)) {
		t.Fatal("expected the separately recorded QNR2 manifest digest")
	}
	if n, err := qledger.GrantCount(manifest); err != nil || n != 1 {
		t.Fatal("expected a single mining grant")
	}
	genesis, err := qledger.New(manifest)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := qledger.EngineGenesis(manifest)
	if err != nil {
		t.Fatal(err)
	}
	light, err := qledger.NewLight(manifest)
	if err != nil {
		t.Fatal(err)
	}
	network := genesis.NetworkID()
	sender, recipient := genesis.Validators()[0].Owner, genesis.Validators()[1].Owner
	owner0, owner1 := hex.EncodeToString(sender[:]), hex.EncodeToString(recipient[:])
	grant := sha256.Sum256(append(append([]byte("QBTC/QNR2/grant\x00"), network[:]...), 0, 0, 0, 0))
	point := hex.EncodeToString(grant[:]) + ":0"
	absent := coinResult{Point: hex.EncodeToString(grant[:]) + ":1"}
	change, err := utxo.ParseAmount(changeAtoms)
	if err != nil {
		t.Fatal(err)
	}
	payment := utxo.Body{
		NetworkID: network, Inputs: []utxo.Outpoint{{TxID: grant}},
		Outputs: []utxo.Output{
			{ConditionType: utxo.ConditionMLDSA65, Amount: utxo.AmountFromUint64(8), OwnerID: recipient},
			{ConditionType: utxo.ConditionMLDSA65, Amount: change, OwnerID: sender},
		},
	}
	encoded, err := utxo.EncodeBody(payment)
	if err != nil {
		t.Fatal(err)
	}
	body := append([]byte("QNR2"), encoded...)
	bodyID := fmt.Sprintf("%x", sha256.Sum256(append([]byte("QBTC/QNR2/tx\x00"), body...)))
	// The only transaction in the isolated network must be one success.
	results := hex.EncodeToString(sm.TxResultsHash([]*abci.ExecTxResult{{}}))
	report := probeReport{Chain: doc.ChainID, ResultsHash: results, BodyID: bodyID, Grant: grantAtoms, Fee: "1", Slot0: changeAtoms, Slot1: "8"}
	if phase != "first" {
		data := probeRead(t, reportPath)
		var saved probeReport
		if json.Unmarshal(data, &saved) != nil || saved.Height < 1 || saved.Checkpoint < saved.Height {
			t.Fatal("invalid saved report")
		}
		report.Height, report.Checkpoint = saved.Height, saved.Checkpoint
		report.TxHash, report.AppHash, report.Successor = saved.TxHash, saved.AppHash, saved.Successor
		if report != saved {
			t.Fatal("saved report does not match the test transfer")
		}
	}
	if phase == "check" || phase == "offline" {
		probeReceipts(t, light, report, body, phase, dir)
		probeCoinSnapshot(t, light, report, payment, phase, dir)
		return
	}

	var status checkpoint
	minimum := max(1, report.Checkpoint)
	probePOST(t, request{Method: "status", MinHeight: strconv.FormatInt(minimum, 10)}, &status, "")
	if status.Height < minimum || status.Chain != report.Chain {
		t.Fatal("unexpected wallet status")
	}
	var submit request
	if phase == "first" {
		h := probeCoins(t, report.Chain, status.Height, owner0, grantAtoms, "100", []coinResult{
			{Point: point, Present: true, Owner: owner0, Atoms: grantAtoms, QBTC: "100", First: "1"}, absent,
		})
		probePOST(t, request{Method: "submit", SignedTx: "AQ=="}, nil, errRequest.Error())
		raw := probeSign(t, manifest, body, network, sender, h+1)
		report.TxHash = fmt.Sprintf("%x", sha256.Sum256(raw))
		submit = request{Method: "submit", SignedTx: base64.StdEncoding.EncodeToString(raw), MinHeight: strconv.FormatInt(h, 10)}
		var ack submission
		probePOST(t, submit, &ack, "")
		if ack.Admission != "admitted" || ack.Hash != report.TxHash || ack.BodyID != bodyID || ack.Fee != report.Fee || ack.Height < h || ack.Chain != report.Chain {
			t.Fatalf("unexpected submission: %+v", ack)
		}
		minimum = ack.Height + 1
	} else {
		probePOST(t, request{Method: "coins", Points: []string{point}, MinHeight: "9223372036854775807"}, nil, errStale.Error())
	}
	var confirmed receipt
	probePOST(t, request{Method: "receipt", Hash: report.TxHash}, &confirmed, "")
	if !confirmed.Confirmed || confirmed.Chain != report.Chain || confirmed.Hash != report.TxHash || confirmed.ResultsHash != report.ResultsHash || confirmed.Index != 0 {
		t.Fatal("invalid receipt")
	}
	if phase == "first" {
		if confirmed.Height < minimum {
			t.Fatal("receipt predates submission")
		}
		report.Height, report.AppHash, report.Successor = confirmed.Height, confirmed.AppHash, confirmed.Successor
		probeReceipts(t, light, report, body, phase, dir)
	} else if confirmed.Height != report.Height || confirmed.AppHash != report.AppHash || confirmed.Successor != report.Successor {
		t.Fatal("historical receipt changed on reopen")
	}
	first := strconv.FormatInt(report.Height, 10)
	coins := []coinResult{
		{Point: point}, absent,
		{Point: bodyID + ":0", Present: true, Owner: owner1, Atoms: "8", QBTC: "0.000000000000000008", First: first},
		{Point: bodyID + ":1", Present: true, Owner: owner0, Atoms: changeAtoms, QBTC: "99.999999999999999991", First: first},
		{Point: bodyID + ":2"},
	}
	h := probeCoins(t, report.Chain, max(status.Height, report.Height), owner0, changeAtoms, "99.999999999999999991", coins)
	report.Checkpoint = probeCoins(t, report.Chain, h, owner1, "8", "0.000000000000000008", coins)
	if phase == "first" {
		probePOST(t, submit, nil, "transfer does not match verified inputs")
		data, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(reportPath, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
