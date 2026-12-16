package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testHost   = "127.0.0.1:28700"
	statusJSON = `{"method":"status"}`
)

func walletRequest(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, walletPath, strings.NewReader(body))
	req.Host = testHost
	req.RemoteAddr = "127.0.0.1:51341"
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestWalletRequestShapes(t *testing.T) {
	id := strings.Repeat("a", 64)
	points := make([]string, 16)
	for i := range points {
		points[i] = fmt.Sprintf("%s:%d", id, i)
	}
	for _, want := range []request{
		{Method: "status"},
		{Method: "status", MinHeight: "1"},
		{Method: "coins", Points: points[:1]},
		{Method: "coins", Points: points, Owner: id, MinHeight: "27"},
		{Method: "submit", SignedTx: "AQ==", MinHeight: "20"},
		{Method: "receipt", Hash: id},
	} {
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readRequest(strings.NewReader(string(raw) + "\n"))
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %#v, %v, want %#v", got, err, want)
		}
	}
}

func TestWalletMalformedBeforeExecution(t *testing.T) {
	g := newGateway(testHost, func(context.Context, request) (any, error) {
		t.Fatal("executed malformed request")
		return nil, nil
	})
	for _, body := range []string{
		"", "null", "[]", "{}", "{", statusJSON + "{}", statusJSON + "!", statusJSON + "\xff",
		`{"method":"unknown"}`, `{"Method":"status"}`, `{"method":"STATUS"}`,
		`{"method":"status","method":"status"}`, `{"method":"status","m\u0065thod":"submit"}`,
		`{"method":"status","secret":"private-material"}`, `{"method":null}`, `{"method":5}`,
		`{"method":"status","min_height":1}`, `{"method":"status","min_height":null}`,
		`{"method":"status","minHeight":"1"}`, `{"method":"status","min_height":""}`,
		`{"method":"status","min_height":"1","min_height":"2"}`, `{"method":"status","owner":"x"}`,
		`{"method":"status","points":["x"]}`, `{"method":"coins"}`, `{"method":"coins","points":[]}`,
		`{"method":"coins","points":null}`, `{"method":"coins","points":[null]}`,
		`{"method":"coins","points":["x","x"]}`, `{"method":"coins","points":["x"],"points":["y"]}`,
		`{"method":"coins","points":["x"],"hash":"h"}`, `{"method":"coins","points":"x"}`,
		`{"method":"coins","points":["0","1","2","3","4","5","6","7","8","9","a","b","c","d","e","f","g"]}`,
		`{"method":"submit"}`, `{"method":"submit","signed_tx":"private-material","owner":"x"}`,
		`{"method":"receipt"}`, `{"method":"receipt","hash":"x","min_height":"1"}`,
		`{"method":"receipt","hash":"x","signed_tx":"x"}`,
	} {
		out := httptest.NewRecorder()
		g.ServeHTTP(out, walletRequest(body))
		if out.Code != http.StatusBadRequest || strings.Contains(out.Body.String(), "private-material") {
			t.Fatalf("unexpected error for %q: %d %q", body, out.Code, out.Body)
		}
	}
}

func TestWalletHTTPBoundary(t *testing.T) {
	for _, addr := range []string{testHost, "127.0.0.2:1", "127.255.255.254:65535"} {
		if !loopback(addr) {
			t.Fatal("rejected loopback", addr)
		}
	}
	for _, addr := range []string{"", ":8080", "0.0.0.0:8080", "192.168.1.2:1", "localhost:1", "[::1]:1",
		"[::ffff:127.0.0.1]:1", "127.0.0.1:0", "127.0.0.1:01", "127.0.0.1:65536", "127.0.0.1"} {
		if loopback(addr) {
			t.Fatal("accepted invalid listener", addr)
		}
	}
	g := newGateway(testHost, func(context.Context, request) (any, error) {
		t.Fatal("unexpected query")
		return nil, nil
	})
	for _, tc := range []struct {
		code   int
		change func(*http.Request)
	}{
		{403, func(r *http.Request) { r.Host = "localhost:28700" }},
		{403, func(r *http.Request) { r.Host = "127.0.0.1:28699" }},
		{403, func(r *http.Request) { r.RemoteAddr = "10.0.0.2:5000" }},
		{403, func(r *http.Request) { r.Header.Set("Origin", "") }},
		{403, func(r *http.Request) { r.Header.Set("Origin", "http://"+testHost) }},
		{404, func(r *http.Request) { r.RequestURI += "?x=1" }},
		{404, func(r *http.Request) { r.RequestURI += "/" }},
		{405, func(r *http.Request) { r.Method = "GET" }},
		{405, func(r *http.Request) { r.Method = "OPTIONS" }},
		{415, func(r *http.Request) { r.Header.Del("Content-Type") }},
		{415, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
		{415, func(r *http.Request) { r.Header.Add("Content-Type", "application/json") }},
		{415, func(r *http.Request) { r.Header.Set("Content-Type", "application/json;charset=iso-8859-1") }},
		{415, func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }},
		{400, func(r *http.Request) { r.Trailer = http.Header{"Origin": {"null"}} }},
		{413, func(r *http.Request) { r.ContentLength = requestLimit + 1 }},
		{413, func(r *http.Request) {
			r.ContentLength = -1
			r.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", requestLimit) + statusJSON))
		}},
	} {
		r := walletRequest(statusJSON)
		tc.change(r)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != tc.code || !json.Valid(w.Body.Bytes()) || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("got %d %s, want %d", w.Code, w.Body.String(), tc.code)
		}
	}
}

func TestWalletExecution(t *testing.T) {
	var calls int
	g := newGateway(testHost, func(ctx context.Context, req request) (any, error) {
		calls++
		until, ok := ctx.Deadline()
		if !ok || time.Until(until) > 20*time.Second || ctx.Err() != nil || req.Method != "status" {
			t.Fatal("invalid query or deadline")
		}
		if calls == 1 {
			return map[string]string{"height": "123"}, nil
		}
		return nil, errors.New("unavailable checkpoint")
	})
	r := walletRequest(statusJSON + strings.Repeat(" ", requestLimit-len(statusJSON)))
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"height":"123"}` ||
		w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unexpected response %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	g.ServeHTTP(w, walletRequest(statusJSON))
	if w.Code != 422 || !strings.Contains(w.Body.String(), "unavailable checkpoint") {
		t.Fatalf("unexpected execution error %d %s", w.Code, w.Body)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w = httptest.NewRecorder()
	g.ServeHTTP(w, walletRequest(statusJSON).WithContext(ctx))
	if w.Code != 504 || calls != 2 {
		t.Fatal("executed canceled request")
	}
}

func TestWalletCLIRequiresExplicitOptionsAndSingleInput(t *testing.T) {
	args := []string{"--experimental", "--rpc", "127.0.0.1:1", "--pin", strings.Repeat("0", 64),
		"--manifest", "missing.bin", "--state", "missing"}
	for _, invalid := range [][]string{
		nil, args[1:], append(args, "extra"), append(args, "--listen=0.0.0.0:80"), append(args, "--listen="),
	} {
		err := run(t.Context(), invalid, strings.NewReader(statusJSON), io.Discard)
		if err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Fatal("accepted invalid options", invalid, err)
		}
	}
	err := run(t.Context(), args, strings.NewReader(statusJSON+statusJSON), io.Discard)
	if !errors.Is(err, errMalformedRequest) {
		t.Fatal("expected input error before opening state", err)
	}
}

func TestWalletDeadlineIncludesCheckpointQueue(t *testing.T) {
	w := &wallet{busy: make(chan struct{}, 1)}
	w.busy <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	g := newGateway(testHost, w.execute)
	_, err := g.invoke(ctx, request{Method: "status"})
	if !errors.Is(err, context.DeadlineExceeded) || len(w.busy) != 1 {
		t.Fatal("did not honor caller deadline while serialized", err)
	}
}
