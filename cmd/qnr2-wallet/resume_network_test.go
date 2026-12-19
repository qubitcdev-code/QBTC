//go:build devnet_integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
)

// Hold the gateway port until the last replay block is requested. This
// exercises the real CLI, HTTP transport, checkpoint and listener order.
func TestResumeGateway(t *testing.T) {
	p := newFollowFixture(t, 6)
	w := p.open(t, true, p.base)
	want := walletPage(t, w, request{Method: "discover_live", Owner: p.owner})
	next := request{Method: "discover_live", Owner: p.owner, Cursor: want.NextCursor}
	tail := walletPage(t, w, next)
	must(t, w.Close())
	before := resumeFiles(t, p)
	hold, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer hold.Close()
	bind := hold.Addr().String()
	lastBlock, release := make(chan struct{}), make(chan struct{})
	peer := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var query struct {
			ID     json.RawMessage
			Method string
			Params struct {
				Height int64 `json:"height,string"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil || query.Params.Height == 0 {
			t.Error("expected a height-specific replay request", err)
			rw.WriteHeader(400)
			return
		}
		h := query.Params.Height
		var value any
		switch query.Method {
		case "block":
			if h == want.Height {
				select {
				case lastBlock <- struct{}{}:
				case <-r.Context().Done():
					return
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			value = p.blocks[h]
		case "commit":
			value = p.commits[h]
		default:
			t.Error("unexpected observer method", query.Method)
			rw.WriteHeader(400)
			return
		}
		body, err := cmtjson.Marshal(value)
		if err != nil {
			t.Error(err)
			rw.WriteHeader(500)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(rw, `{"jsonrpc":"2.0","id":%s,"result":%s}`, query.ID, body)
	}))
	defer peer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	args := []string{"--experimental", "--rpc", strings.TrimPrefix(peer.URL, "http://"),
		"--manifest", p.manifest, "--pin", p.pin, "--state", p.dir,
		"--snapshot", p.base.path, "--snapshot-pin", p.base.pin, "--follow",
		"--listen", bind, "--resume-blocks", "5"}
	done := make(chan error, 1)
	go func() { done <- run(ctx, args, nil, io.Discard) }()
	select {
	case err := <-done:
		t.Fatal("gateway exited before the last replay block", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-lastBlock:
	}
	must(t, hold.Close())
	close(release)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	check := func(query request, expected ownerPage) {
		t.Helper()
		body, err := json.Marshal(query)
		must(t, err)
		for {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+bind+walletPath, bytes.NewReader(body))
			must(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				select {
				case err := <-done:
					t.Fatal("gateway failed to start", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(20 * time.Millisecond):
					continue
				}
			}
			defer resp.Body.Close()
			var got ownerPage
			must(t, json.NewDecoder(resp.Body).Decode(&got))
			if resp.StatusCode != 200 || !reflect.DeepEqual(got, expected) {
				t.Fatal("changed live response after restart", resp.StatusCode)
			}
			return
		}
	}
	check(request{Method: "discover_live", Owner: p.owner, AtSuccessor: want.Successor}, want)
	check(next, tail)
	cancel()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("gateway did not stop")
	}
	if resumeFiles(t, p) != before {
		t.Fatal("gateway recovery changed durable records")
	}
}
