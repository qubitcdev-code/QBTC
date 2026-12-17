package main

import (
	"bytes"
	"crypto/sha256"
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

	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
	bolt "go.etcd.io/bbolt"
)

// Exercise the derived index independently of the snapshot wire decoder.
// The synthetic signed headers are used only for checkpoint comparisons.
func ownerFixture(t *testing.T, c *testClient, h int64, count int) *ownerIndex {
	t.Helper()
	coins := make(map[utxo.Outpoint]qledger.Coin)
	large, err := utxo.ParseQBTC("100")
	must(t, err)
	for _, v := range []byte{1, 2} {
		for i := count - 1; i >= 0; i-- {
			p := utxo.Outpoint{TxID: utxo.Hash{v, byte(i/16 + 1)}, Index: uint32(i % 16)}
			coin := qledger.Coin{Value: utxo.AmountFromUint64(1), First: h, Owner: utxo.Hash{v}}
			if i == 0 {
				coin.Value = large
				coin.First = 999
			}
			coins[p] = coin
		}
	}
	idx, err := buildOwnerIndex(&qledger.Snapshot{Successor: &c.peer.commits[h].SignedHeader, Coins: coins}, utxo.Hash{9})
	must(t, err)
	clear(coins)
	return idx
}

func TestHistoricalOwnerPages(t *testing.T) {
	c := newClient(t)
	c.wallet.peer = nil // No fallback to an observer, even when a page is unavailable.
	g := newGateway(testHost, c.execute)
	req := request{Method: "discover", Owner: fmt.Sprintf("%x", utxo.Hash{1}), MinHeight: "3"}
	post := func(code int) ownerPage {
		t.Helper()
		raw, err := json.Marshal(req)
		must(t, err)
		out := httptest.NewRecorder()
		g.ServeHTTP(out, walletRequest(string(raw)))
		if out.Code != code {
			t.Fatalf("unexpected response %d %s", out.Code, out.Body.String())
		}
		var page ownerPage
		if code == http.StatusOK {
			must(t, json.Unmarshal(out.Body.Bytes(), &page))
			if !page.Historical || page.Owner != req.Owner || page.SnapshotSHA256 != fmt.Sprintf("%x", utxo.Hash{9}) ||
				page.checkpoint != checkpointOf(&c.peer.commits[4].SignedHeader) || page.Coins == nil {
				t.Fatalf("incorrect page metadata: %+v", page)
			}
		} else if bytes.Contains(out.Body.Bytes(), []byte("total_atoms")) {
			t.Fatal("an error returned a balance")
		}
		return page
	}
	post(http.StatusUnprocessableEntity)
	for _, count := range []int{1, 16, 17, 32, 35} {
		must(t, c.installIndex(ownerFixture(t, c, 4, count)))
		req.Cursor = ""
		expected := make([]string, 0, count)
		for i := 0; i < count; i++ {
			expected = append(expected, fmt.Sprintf("%x:%d", utxo.Hash{1, byte(i/16 + 1)}, i%16))
		}
		var all []string
		for len(all) < count {
			page := post(http.StatusOK)
			value, err := utxo.ParseQBTC("100")
			must(t, err)
			value, err = value.Add(utxo.AmountFromUint64(uint64(count - 1)))
			must(t, err)
			if page.TotalOutputs != count || page.Offset != len(all) || len(page.Coins) != min(16, count-len(all)) ||
				page.TotalAtoms != value.String() || page.TotalQBTC != value.QBTCString() {
				t.Fatal("wrong total, offset or page size", page)
			}
			for _, coin := range page.Coins {
				i := len(all)
				if !coin.Present || coin.Point != expected[i] || coin.Owner != req.Owner {
					t.Fatal("wrong output order", coin)
				}
				if i == 0 {
					if coin.Atoms != "100000000000000000000" || coin.QBTC != "100" || coin.First != "999" {
						t.Fatal("lost locked grant", coin)
					}
				} else if coin.Atoms != "1" || coin.QBTC != "0.000000000000000001" || coin.First != "4" {
					t.Fatal("wrong single atom", coin)
				}
				all = append(all, coin.Point)
			}
			if (page.NextCursor != "") != (len(all) < count) {
				t.Fatal("wrong continuation")
			}
			req.Cursor = page.NextCursor
		}
	}
	req.Owner = strings.Repeat("cc", 32)
	empty := post(http.StatusOK)
	if len(empty.Coins) != 0 || empty.TotalAtoms != "0" || empty.TotalQBTC != "0" || empty.TotalOutputs != 0 || empty.NextCursor != "" {
		t.Fatal("incorrect empty result")
	}
	req.MinHeight = "4"
	post(http.StatusUnprocessableEntity)
	if c.last != nil {
		t.Fatal("historical reads advanced the live checkpoint")
	}
}

func TestOwnerCursorBoundaries(t *testing.T) {
	c := newClient(t)
	owner := utxo.Hash{1}
	req := request{Method: "discover", Owner: hex.EncodeToString(owner[:])}
	idx := ownerFixture(t, c, 4, 32)
	first, err := idx.discover(req, 1)
	must(t, err)
	cursor := first.NextCursor
	if cursor == "" {
		t.Fatal("missing continuation")
	}
	for _, text := range []string{
		"1", cursor + "0", cursor[1:], strings.ToUpper(cursor), strings.Repeat("f", len(cursor)),
		cursor[:16] + strings.Repeat("0", 64), idx.cursor(owner, 0), idx.cursor(owner, 1), idx.cursor(owner, 17),
		idx.cursor(owner, 32), idx.cursor(utxo.Hash{2}, 16),
	} {
		req.Cursor = text
		if _, err := idx.discover(req, 1); !errors.Is(err, errRequest) {
			t.Fatal("accepted invalid cursor", text)
		}
	}
	req.Cursor = cursor
	for _, field := range []string{"pin", "height", "chain", "app", "block"} {
		other := *idx
		header := *idx.signed.Header
		commit := *idx.signed.Commit
		signed := *idx.signed
		signed.Header, signed.Commit = &header, &commit
		other.signed = &signed
		switch field {
		case "pin":
			other.pin[0] ^= 1
		case "height":
			header.Height++
		case "chain":
			header.ChainID += "-other"
		case "app":
			header.AppHash = bytes.Clone(header.AppHash)
			header.AppHash[0] ^= 1
		case "block":
			commit.BlockID.Hash = bytes.Clone(commit.BlockID.Hash)
			commit.BlockID.Hash[0] ^= 1
		}
		if _, err := other.discover(req, 1); !errors.Is(err, errRequest) {
			t.Fatal("mixed cursor", field)
		}
	}
	rebuilt := ownerFixture(t, c, 4, 32)
	page, err := rebuilt.discover(req, 1)
	must(t, err)
	if page.Offset != 16 || len(page.Coins) != 16 || page.NextCursor != "" {
		t.Fatal("unstable rebuilt page")
	}
}

func TestOwnerSnapshotRecovery(t *testing.T) {
	c := newClient(t)
	must(t, c.publish(&c.peer.commits[5].SignedHeader, 1))
	idx := ownerFixture(t, c, 4, 17)
	must(t, c.installIndex(idx))
	req := request{Method: "discover", Owner: fmt.Sprintf("%x", utxo.Hash{1})}
	first, err := c.execute(t.Context(), req)
	must(t, err)
	req.Cursor = first.(ownerPage).NextCursor
	must(t, c.Close())
	w, err := openWallet(observer, c.file, c.pin, c.dir, false, snapshotSource{})
	must(t, err)
	defer w.Close()
	if w.last == nil || w.last.Height != 5 || w.index != nil || w.ownerAnchor == nil || w.ownerAnchor.Height != 4 {
		t.Fatal("snapshot changed the live checkpoint")
	}
	if _, err = w.execute(t.Context(), req); !errors.Is(err, errIndex) {
		t.Fatal("served without an index")
	}
	if err = w.installIndex(ownerFixture(t, c, 3, 17)); !errors.Is(err, errStale) || w.index != nil {
		t.Fatal("accepted older snapshot")
	}
	must(t, w.installIndex(ownerFixture(t, c, 4, 17)))
	page, err := w.execute(t.Context(), req)
	must(t, err)
	if page.(ownerPage).Offset != 16 || w.last.Height != 5 {
		t.Fatal("wrong recovered continuation")
	}
	must(t, w.installIndex(ownerFixture(t, c, 5, 17)))
	if _, err = w.execute(t.Context(), req); !errors.Is(err, errRequest) {
		t.Fatal("accepted stale cursor")
	}
	must(t, w.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(checkpointBucket).Put(ownerCheckpointKey, []byte("{}")) }))
	if err = w.installIndex(idx); !errors.Is(err, errCheckpoint) {
		t.Fatal("accepted damaged snapshot checkpoint")
	}
}

func TestOwnerCheckpointIntegrity(t *testing.T) {
	for _, mode := range []string{"missing header", "missing digest", "wrong digest", "invalid header"} {
		t.Run(mode, func(t *testing.T) {
			c := newClient(t)
			must(t, c.Close())
			// An existing wallet that never enabled discovery has neither key.
			w, err := openWallet(observer, c.file, c.pin, c.dir, false, snapshotSource{})
			must(t, err)
			defer w.Close()
			if w.ownerAnchor != nil || w.index != nil {
				t.Fatal("unexpected anchor in a light wallet")
			}
			must(t, w.installIndex(ownerFixture(t, c, 4, 1)))
			must(t, w.db.Update(func(tx *bolt.Tx) error {
				b := tx.Bucket(checkpointBucket)
				switch mode {
				case "missing header":
					return b.Delete(ownerCheckpointKey)
				case "missing digest":
					return b.Delete(ownerDigestKey)
				case "wrong digest":
					return b.Put(ownerDigestKey, make([]byte, sha256.Size))
				default:
					raw := []byte("{}")
					if err := b.Put(ownerCheckpointKey, raw); err != nil {
						return err
					}
					sum := sha256.Sum256(raw)
					return b.Put(ownerDigestKey, sum[:])
				}
			}))
			if err = w.installIndex(ownerFixture(t, c, 3, 1)); !errors.Is(err, errCheckpoint) {
				t.Fatal("accepted replacement over a damaged checkpoint", err)
			}
			must(t, w.Close())
			if reopened, err := openWallet(observer, c.file, c.pin, c.dir, false, snapshotSource{}); !errors.Is(err, errCheckpoint) {
				if reopened != nil {
					reopened.Close()
				}
				t.Fatal("ignored damaged history when opening without a snapshot", err)
			}
		})
	}
}

func TestOwnerAnchorWithoutSnapshot(t *testing.T) {
	c := newClient(t)
	doc, err := qledger.EngineGenesis(walletManifest(t))
	must(t, err)
	idx := ownerFixture(t, c, 4, 1)
	header := *idx.signed.Header
	header.AppHash = bytes.Clone(header.AppHash)
	header.AppHash[0] ^= 1
	other := signWalletHeader(t, doc, &header)
	idx.signed = &other
	must(t, c.installIndex(idx))
	must(t, c.Close())
	w, err := openWallet(observer, c.file, c.pin, c.dir, false, snapshotSource{})
	must(t, err)
	defer w.Close()
	w.peer = c.peer
	c.peer.tip = 4
	for _, req := range []request{{Method: "status"}, {Method: "receipt", Hash: hex.EncodeToString(c.peer.tx.Hash)}} {
		if _, err := w.execute(t.Context(), req); !errors.Is(err, errStale) || w.last != nil {
			t.Fatal("accepted a conflict with the saved historical header", req, err)
		}
	}
	// Its parent is still consistent and can advance the live checkpoint.
	c.peer.tip = 3
	_, err = w.execute(t.Context(), request{Method: "status"})
	must(t, err)
	if w.last.Height != 3 || w.ownerAnchor.Height != 4 || w.index != nil {
		t.Fatal("live and historical checkpoints were conflated")
	}
}

func TestOwnerSnapshotValidation(t *testing.T) {
	c := newClient(t)
	signed := &c.peer.commits[4].SignedHeader
	if _, err := buildOwnerIndex(nil, utxo.Hash{}); err == nil {
		t.Fatal("missing snapshot")
	}
	for _, coins := range []map[utxo.Outpoint]qledger.Coin{
		nil,
		{{Index: 16}: {Value: utxo.AmountFromUint64(1), First: 1}},
		{{}: {Value: utxo.AmountFromUint64(1)}},
		{{}: {First: 1}},
		{{}: {Value: utxo.MaxAmount(), First: 1}, {Index: 1}: {Value: utxo.AmountFromUint64(1), First: 1}},
	} {
		if _, err := buildOwnerIndex(&qledger.Snapshot{Coins: coins, Successor: signed}, utxo.Hash{}); err == nil {
			t.Fatal("accepted invalid coin set")
		}
	}
	dir := filepath.Join(t.TempDir(), "state")
	args := []string{"--experimental", "--rpc", observer, "--manifest", c.file, "--pin", c.pin, "--state", dir, "--init"}
	for _, flags := range [][]string{
		{"--snapshot", c.file}, {"--snapshot-pin", c.pin}, {"--snapshot=", "--snapshot-pin="},
		{"--snapshot", c.file, "--snapshot", c.file, "--snapshot-pin", c.pin},
		{"--snapshot", c.file, "--snapshot-pin", c.pin, "--snapshot-pin", c.pin},
		{"--snapshot", c.file, "--snapshot-pin", strings.ToUpper(c.pin)},
		{"--snapshot", c.file, "--snapshot-pin", c.pin},
	} {
		err := run(t.Context(), append(args, flags...), strings.NewReader(`{"method":"discover","owner":"`+c.pin+`"}`), io.Discard)
		if err == nil {
			t.Fatal("accepted invalid snapshot options", flags)
		}
		if _, err = os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("created state before snapshot verification")
		}
	}
}

func TestDiscoverRequestShapes(t *testing.T) {
	owner := strings.Repeat("ab", 32)
	for _, text := range []string{
		`{"method":"discover"}`,
		`{"method":"discover","owner":"x","points":["a"]}`,
		`{"method":"discover","owner":"x","signed_tx":"x"}`,
		`{"method":"discover","owner":"x","hash":"x"}`,
		`{"method":"discover","owner":"x","cursor":""}`,
		`{"method":"discover","owner":"x","cursor":1}`,
		`{"method":"discover","owner":"x","cursor":"a","cursor":"b"}`,
		`{"method":"discover","owner":"x","snapshot":"/path"}`,
		`{"method":"status","cursor":"a"}`,
		`{"method":"submit","signed_tx":"x","cursor":"a"}`,
		`{"method":"receipt","hash":"x","cursor":"a"}`,
		`{"method":"coins","points":["x"],"cursor":"a"}`,
	} {
		if _, err := readRequest(strings.NewReader(text)); !errors.Is(err, errMalformedRequest) {
			t.Fatal("accepted invalid request", text)
		}
	}
	w := wallet{busy: make(chan struct{}, 1)}
	if _, err := w.execute(t.Context(), request{Method: "discover", Owner: strings.ToUpper(owner)}); !errors.Is(err, errRequest) {
		t.Fatal("noncanonical owner")
	}
	if _, err := w.execute(t.Context(), request{Method: "discover", Owner: owner, MinHeight: "01"}); !errors.Is(err, errRequest) {
		t.Fatal("noncanonical height")
	}
}
