package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	cbytes "github.com/cometbft/cometbft/libs/bytes"
	rpc "github.com/cometbft/cometbft/rpc/client"
	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cometbft/cometbft/types"
)

type upstream interface {
	Commit(context.Context, *int64) (*ctypes.ResultCommit, error)
	Tx(context.Context, []byte, bool) (*ctypes.ResultTx, error)
	ABCIQueryWithOptions(context.Context, string, cbytes.HexBytes, rpc.ABCIQueryOptions) (*ctypes.ResultABCIQuery, error)
	BroadcastTxSync(context.Context, types.Tx) (*ctypes.ResultBroadcastTx, error)
}

var errUnavailable = errors.New("verified data unavailable from observer")

// Distinguish a reported code of zero from a missing code. The generic
// CometBFT client decodes both into a zero-valued uint32.
type broadcastKey struct{}
type blockKey struct{}

func explicitField(object []byte, name string) json.RawMessage {
	d := json.NewDecoder(bytes.NewReader(object))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	seen := map[string]bool{}
	var result json.RawMessage
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok || seen[key] || (strings.EqualFold(key, name) && key != name) {
			return nil
		}
		seen[key] = true
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return nil
		}
		if key == name {
			result = raw
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil
	}
	if _, err := d.Token(); err != io.EOF {
		return nil
	}
	return result
}

func explicitCode(data []byte) bool {
	raw := explicitField(explicitField(data, "result"), "code")
	var code *uint32
	return json.Unmarshal(raw, &code) == nil && code != nil
}

type boundedTransport struct{ next http.RoundTripper }

func (t boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, errUnavailable
	}
	limit := 1 << 20
	if req.Context().Value(blockKey{}) == true {
		// A full 1 MiB transaction payload also needs base64 and headers.
		limit = 2 << 20
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err != nil || len(data) > limit || (req.Context().Value(broadcastKey{}) == true && !explicitCode(data)) {
		return nil, errUnavailable
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return r, nil
}

func connect(address string) (upstream, error) {
	a, err := netip.ParseAddrPort(address)
	if err != nil || a.String() != address || a.Port() == 0 || !a.Addr().Is4() || !(a.Addr().IsLoopback() || a.Addr().IsPrivate()) {
		return nil, errors.New("expected private IPv4:port or loopback IPv4:port")
	}
	client := &http.Client{Transport: boundedTransport{&http.Transport{DisableCompression: true, IdleConnTimeout: 30 * time.Second}},
		Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errUnavailable }}
	return rpchttp.NewWithClient("http://"+address, "/websocket", client)
}

// A signed successor and the transaction index may become visible later.
// Retry reads only, under the caller's deadline.
func readUntil[T any](ctx context.Context, f func() (*T, error)) (*T, error) {
	for {
		result, err := f()
		if err == nil && result != nil {
			return result, nil
		}
		select {
		case <-ctx.Done():
			return nil, errUnavailable
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (w *wallet) header(ctx context.Context, h int64) (*types.SignedHeader, error) {
	var height *int64
	if h > 0 {
		height = &h
	}
	r, err := readUntil(ctx, func() (*ctypes.ResultCommit, error) { return w.peer.Commit(ctx, height) })
	if err != nil || r.Header == nil || r.Commit == nil || (height != nil && r.Height != h) {
		return nil, errUnavailable
	}
	return &r.SignedHeader, nil
}
