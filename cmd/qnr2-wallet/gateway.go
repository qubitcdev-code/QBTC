package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

const (
	walletPath   = "/qnr2/v1/wallet"
	requestLimit = 256 << 10
	queryTimeout = 20 * time.Second
)

var (
	errMalformedRequest = errors.New("invalid wallet request")
	errRequestSize      = errors.New("wallet request exceeds 256 KiB")
)

type request struct {
	Method      string   `json:"method"`
	Owner       string   `json:"owner,omitempty"`
	Cursor      string   `json:"cursor,omitempty"`
	AtSuccessor string   `json:"at_successor,omitempty"`
	MinHeight   string   `json:"min_height,omitempty"`
	SignedTx    string   `json:"signed_tx,omitempty"`
	Hash        string   `json:"hash,omitempty"`
	Points      []string `json:"points,omitempty"`
}

// Read exact field names and reject duplicates before decoding values.
// Ordinary struct decoding accepts case variants and last-write-wins keys.
func readRequest(src io.Reader) (request, error) {
	raw, err := io.ReadAll(io.LimitReader(src, requestLimit+1))
	if len(raw) > requestLimit {
		return request{}, errRequestSize
	}
	if err != nil || !utf8.Valid(raw) {
		return request{}, errMalformedRequest
	}
	var req request
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return request{}, errMalformedRequest
	}
	fields := map[string]*string{
		"method": &req.Method, "owner": &req.Owner, "min_height": &req.MinHeight,
		"signed_tx": &req.SignedTx, "hash": &req.Hash, "cursor": &req.Cursor, "at_successor": &req.AtSuccessor,
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return request{}, errMalformedRequest
		}
		if key == "points" {
			if req.Points != nil || d.Decode(&req.Points) != nil || len(req.Points) < 1 || len(req.Points) > qledger.MaxQueryPoints {
				return request{}, errMalformedRequest
			}
			seen := make(map[string]bool)
			for _, point := range req.Points {
				if point == "" || seen[point] {
					return request{}, errMalformedRequest
				}
				seen[point] = true
			}
			continue
		}
		name, _ := key.(string)
		field := fields[name]
		if field == nil || *field != "" || d.Decode(field) != nil || *field == "" {
			return request{}, errMalformedRequest
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return request{}, errMalformedRequest
	}
	if _, err := d.Token(); err != io.EOF || !req.validShape() {
		return request{}, errMalformedRequest
	}
	return req, nil
}

func (req request) validShape() bool {
	if req.AtSuccessor != "" && req.Method != "discover_live" {
		return false
	}
	if req.Method == "discover" || req.Method == "discover_live" {
		return req.Owner != "" && req.Points == nil && req.Hash == "" && req.SignedTx == ""
	}
	if req.Cursor != "" {
		return false
	}
	switch req.Method {
	case "status":
		return req.Owner == "" && req.Points == nil && req.SignedTx == "" && req.Hash == ""
	case "coins":
		return req.Points != nil && req.SignedTx == "" && req.Hash == ""
	case "submit":
		return req.SignedTx != "" && req.Points == nil && req.Owner == "" && req.Hash == ""
	case "receipt":
		return req.Hash != "" && req.Points == nil && req.Owner == "" && req.SignedTx == "" && req.MinHeight == ""
	default:
		return false
	}
}

type gateway struct {
	host    string
	execute func(context.Context, request) (any, error)
}

func newGateway(host string, execute func(context.Context, request) (any, error)) *gateway {
	return &gateway{host: host, execute: execute}
}

// Include time waiting for the checkpoint lock in the query deadline.
func (g *gateway) invoke(ctx context.Context, req request) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return g.execute(ctx, req)
}

func loopback(address string) bool {
	p, err := netip.ParseAddrPort(address)
	return err == nil && p.Addr().Is4() && p.Addr().IsLoopback() && p.Port() != 0 && p.String() == address
}

func acceptsJSON(h http.Header) bool {
	if len(h.Values("Content-Type")) != 1 || len(h.Values("Content-Encoding")) != 0 {
		return false
	}
	media, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	return err == nil && media == "application/json" &&
		(len(params) == 0 || (len(params) == 1 && strings.EqualFold(params["charset"], "utf-8")))
}

func respond(w http.ResponseWriter, status int, result any) {
	data, err := json.Marshal(result)
	if err != nil {
		status = http.StatusInternalServerError
		data = []byte(`{"error":"cannot encode wallet response"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, reason string) { respond(w, status, map[string]string{"error": reason}) }
	switch {
	case !loopback(r.RemoteAddr) || r.Host != g.host || len(r.Header.Values("Origin")) != 0:
		fail(http.StatusForbidden, "local requests only")
	case r.RequestURI != walletPath:
		fail(http.StatusNotFound, "unknown wallet path")
	case r.Method != http.MethodPost:
		w.Header().Set("Allow", http.MethodPost)
		fail(http.StatusMethodNotAllowed, "POST required")
	case !acceptsJSON(r.Header):
		fail(http.StatusUnsupportedMediaType, "application/json required")
	case r.ContentLength > requestLimit:
		fail(http.StatusRequestEntityTooLarge, errRequestSize.Error())
	default:
		req, err := readRequest(r.Body)
		if errors.Is(err, errRequestSize) {
			fail(http.StatusRequestEntityTooLarge, errRequestSize.Error())
			return
		}
		if err != nil || len(r.Trailer) != 0 {
			fail(http.StatusBadRequest, errMalformedRequest.Error())
			return
		}
		result, err := g.invoke(r.Context(), req)
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			fail(http.StatusGatewayTimeout, err.Error())
		case err != nil:
			fail(http.StatusUnprocessableEntity, err.Error())
		default:
			respond(w, http.StatusOK, result)
		}
	}
}
