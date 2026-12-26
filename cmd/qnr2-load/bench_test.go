package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func TestBenchmarkGrants(t *testing.T) {
	const (
		count = 10
		share = 10 * utxo.AtomicUnitsPerQBTC
		size  = ml.PubKeySize + 8 + 32
	)
	raw, err := os.ReadFile("../../docs/protocol/testdata/native-v1/vectors.json")
	must(t, err)
	var fixture struct{ Manifest string }
	must(t, json.Unmarshal(raw, &fixture))
	m, err := hex.DecodeString(fixture.Manifest)
	must(t, err)
	copy(m, "QNR2")
	var w workload
	pk, key := mldsa65.NewKeyFromSeed(&[32]byte{88})
	w.keys[0] = key
	owner := utxo.OwnerID([ml.PubKeySize]byte(pk.Bytes()))
	copy(m[44+size-32:], owner[:])
	le := binary.LittleEndian
	m = le.AppendUint32(m[:44+4*size], count)
	for range count {
		m = le.AppendUint64(append(m, byte(issuance.Mining)), share)
		m = le.AppendUint64(m, 0)
		m = le.AppendUint64(append(m, owner[:]...), 1)
	}
	db, err := qledger.Open(filepath.Join(t.TempDir(), "bench.db"), m)
	must(t, err)
	defer db.Close()
	if _, _, err := w.presign(db, count+1); err == nil {
		t.Fatal("signed more transactions than grants")
	}
	txs, rows, err := w.presign(db, count)
	must(t, err)
	s, _ := db.Tip()
	net := s.NetworkID()
	for i := range count {
		fee := []uint64{8, 16, 32}[i%3]
		hash := sha256.Sum256(txs[i])
		if rows[i] != (receipt{Index: i, Hash: hex.EncodeToString(hash[:]), Fee: fee}) {
			t.Fatalf("invalid receipt for grant %d", i)
		}
		tx, err := utxo.DecodeTransaction(txs[i][4:])
		must(t, err)
		prefix := append([]byte("QBTC/QNR2/grant\x00"), net[:]...)
		id := sha256.Sum256(le.AppendUint32(prefix, uint32(i)))
		if len(tx.Inputs) != 1 || tx.Inputs[0] != (utxo.Outpoint{TxID: id}) || len(tx.Outputs) != 1 ||
			tx.Outputs[0].OwnerID != s.Validators()[1+i%3].Owner || tx.Outputs[0].Amount != utxo.AmountFromUint64(share-fee) {
			t.Fatalf("invalid spend for grant %d", i)
		}
	}
	// Reversing the order must not break authorization or create dependencies.
	slices.Reverse(txs)
	_, err = db.Apply(qledger.Block{Height: 1, Time: time.Unix(int64(le.Uint64(m[36:])), 0).UTC(), Hash: utxo.Hash{1}, Transactions: txs})
	must(t, err)
	must(t, db.Audit())
	if _, _, err := w.presign(db, 1); err == nil {
		t.Fatal("reused a spent grant")
	}
}

type benchTransport func(*http.Request) (*http.Response, error)

func (f benchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBenchmarkOffer(t *testing.T) {
	for _, rate := range []int{10, 50, 100, sustainedRate, highRate} {
		t.Run(fmt.Sprint(rate), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const delay = 400 * time.Millisecond
				var calls [33]atomic.Int32
				transport := benchTransport(func(r *http.Request) (*http.Response, error) {
					defer r.Body.Close()
					var req struct {
						ID     int
						Method string
						Params struct{ Tx []byte }
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != "broadcast_tx_sync" || len(req.Params.Tx) != 1 {
						t.Errorf("invalid request: %v", err)
						return nil, mismatch
					}
					calls[req.Params.Tx[0]].Add(1)
					time.Sleep(delay)
					hash := sha256.Sum256(req.Params.Tx)
					code := 0
					switch req.Params.Tx[0] {
					case 1:
						code = 1
					case 2:
						hash[0] ^= 1
					case 3:
						return nil, context.DeadlineExceeded
					}
					body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"code":%d,"hash":"%X"}}`, req.ID, code, hash)
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewBufferString(body))}, nil
				})
				client, err := rpc.NewWithClient("http://localhost:26657", "/websocket", &http.Client{Transport: transport})
				must(t, err)
				txs := make([]chan []byte, 33)
				rows := make([]receipt, len(txs))
				for i := range txs {
					txs[i] = make(chan []byte, 1)
					txs[i] <- []byte{byte(i)}
				}
				must(t, offer(t.Context(), client, time.Now(), rate, txs, rows))
				for i, row := range rows {
					if n := calls[i].Load(); n != 1 {
						t.Fatalf("payment %d sent %d times", i, n)
					}
					want := time.Second * time.Duration(i) / time.Duration(rate)
					// The 33rd call may need to wait for a free slot.
					if i == 32 {
						want = max(want, delay)
					}
					status := "admitted"
					if i < 4 {
						status = []string{"admitted", "rejected", "mismatch", "unknown"}[i]
					}
					if row.SentUS != want.Microseconds() || row.AckUS != (want+delay).Microseconds() || row.Status != status {
						t.Fatalf("unexpected RPC result at index %d: %+v", i, row)
					}
				}
			})
		})
	}
}

func TestBroadcastConnectionReuse(t *testing.T) {
	client := privateHTTP()
	defer client.CloseIdleConnections()
	tr := client.Transport.(*http.Transport)
	const slots = 32
	if tr.MaxIdleConnsPerHost != slots || tr.MaxIdleConns != slots || tr.MaxConnsPerHost != slots ||
		tr.Proxy != nil || !tr.DisableCompression || client.Timeout != 4*time.Second ||
		client.CheckRedirect(nil, nil) != mismatch {
		t.Fatal("changed private RPC bounds")
	}
	// Hold an entire burst open, then send another on the same transport.
	// The pipes exercise HTTP keep-alive without external listeners.
	var dials atomic.Int32
	ready, reply := make(chan struct{}, slots), make(chan struct{}, slots)
	defer close(reply)
	tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		conn, peer := net.Pipe()
		go func() {
			defer peer.Close()
			reader := bufio.NewReader(peer)
			for {
				req, err := http.ReadRequest(reader)
				if err != nil {
					return
				}
				req.Body.Close()
				ready <- struct{}{}
				<-reply
				if _, err := io.WriteString(peer, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"); err != nil {
					return
				}
			}
		}()
		return conn, nil
	}
	for range 2 {
		done := make(chan error, slots)
		for range slots {
			go func() {
				res, err := client.Post("http://127.0.0.1:28665", "application/json", nil)
				if err == nil {
					err = res.Body.Close()
				}
				done <- err
			}()
		}
		for range slots {
			select {
			case <-ready:
			case err := <-done:
				t.Fatal("request failed before the full burst", err)
			}
		}
		for range slots {
			reply <- struct{}{}
		}
		for range slots {
			must(t, <-done)
		}
		if dials.Load() != slots {
			t.Fatalf("two bursts must share %d connections, observed %d", slots, dials.Load())
		}
	}
}

func TestHighRateDrainBoundaries(t *testing.T) {
	for _, seconds := range []int{30, 300, 1800} {
		window := time.Duration(seconds) * time.Second
		joined := window + 180*time.Second
		confirmed := (window + 150*time.Second).Microseconds()
		rows := []receipt{
			{ConfirmedUS: confirmed, AckUS: joined.Microseconds()},
			{ConfirmedUS: window.Microseconds(), AckUS: window.Microseconds()},
		}
		must(t, checkHighRateDrain(rows, window, joined))
		rows[0].ConfirmedUS++
		if checkHighRateDrain(rows, window, joined) == nil {
			t.Fatal("accepted the last confirmation after the cutoff")
		}
		rows[0].ConfirmedUS--
		if checkHighRateDrain(rows, window, joined+time.Microsecond) == nil {
			t.Fatal("accepted a late worker join")
		}
		if checkHighRateDrain(rows, window, joined-time.Microsecond) == nil {
			t.Fatal("accepted an acknowledgement after the worker join")
		}
	}
}

func TestBenchmarkTelemetry(t *testing.T) {
	dir := t.TempDir()
	rows := []receipt{
		{Index: 0, Hash: "abc", Fee: 8, SentUS: 0, AckUS: 100, Status: "admitted", Height: 8, IncludedUS: 500000, ConfirmedUS: 1500000},
		{Index: 1, Hash: "def", Fee: 16, SentUS: 10000, AckUS: 10500, Status: "unknown", Height: 9, IncludedUS: 1500000, ConfirmedUS: 6000000},
	}
	must(t, writeReceipts(dir, rows, 100, 5, 6000001*time.Microsecond, false))
	if writeReceipts(dir, nil, 10, 30, 0, false) == nil {
		t.Fatal("overwrote existing receipt log")
	}
	data, err := os.ReadFile(filepath.Join(dir, "transactions.jsonl"))
	must(t, err)
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	if len(lines) != len(rows) {
		t.Fatal("receipt count")
	}
	for i, line := range lines {
		var got receipt
		must(t, json.Unmarshal(line, &got))
		if got != rows[i] {
			t.Fatalf("changed receipt %d: %+v", i, got)
		}
	}
	data, err = os.ReadFile(filepath.Join(dir, "benchmark.json"))
	must(t, err)
	var meta map[string]int64
	must(t, json.Unmarshal(data, &meta))
	if len(meta) != 3 || meta["rate"] != 100 || meta["seconds"] != 5 || meta["elapsed_us"] != 6000001 {
		t.Fatalf("incorrect offer or drain timing: %v", meta)
	}
	dir = t.TempDir()
	must(t, writeReceipts(dir, rows, sustainedRate, 30, 31*time.Second, true))
	data, err = os.ReadFile(filepath.Join(dir, "benchmark.json"))
	must(t, err)
	var profile map[string]any
	must(t, json.Unmarshal(data, &profile))
	if len(profile) != 4 || profile["resident_index"] != true || profile["elapsed_us"] != float64(31_000_000) {
		t.Fatalf("wrong live replay profile: %v", profile)
	}
	dir = t.TempDir()
	must(t, writeReceipts(dir, rows, 220, 30, 31*time.Second, false))
	data, err = os.ReadFile(filepath.Join(dir, "benchmark.json"))
	must(t, err)
	var fast map[string]int64
	must(t, json.Unmarshal(data, &fast))
	if len(fast) != 5 || fast["rate"] != 220 || fast["target_tps"] != 200 || fast["lanes"] != 2048 {
		t.Fatal("wrong high-rate metadata", fast)
	}
}
