package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

func endpoint(subnet string, i int) (*rpc.HTTP, error) {
	p, err := netip.ParsePrefix(subnet)
	if err != nil || !p.Addr().Is4() || !p.Addr().IsPrivate() || p.Bits() != 24 || p != p.Masked() {
		return nil, mismatch
	}
	a := p.Addr().As4()
	a[3] = byte(10 + i)
	url := fmt.Sprintf("http://%s:%d", netip.AddrFrom4(a), 28657+i*2)
	return rpc.NewWithClient(url, "/websocket", privateHTTP())
}

// Keep burst connections available to the next group of broadcasts.
// The scheduler still limits the total number of outstanding payments.
func privateHTTP() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DisableCompression:  true,
			MaxConnsPerHost:     broadcastSlots,
			MaxIdleConns:        broadcastSlots,
			MaxIdleConnsPerHost: broadcastSlots,
			IdleConnTimeout:     90 * time.Second,
		},
		Timeout:       4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return mismatch },
	}
}

func fetch(c *rpc.HTTP, h int64) (decision, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var last error
	for ctx.Err() == nil {
		b, err := c.Block(ctx, &h)
		if err == nil && b != nil && b.Block != nil {
			sig, e := c.Commit(ctx, &h)
			if e == nil && sig != nil && sig.Commit != nil && sig.Commit.BlockID.Equals(b.BlockID) {
				return decision{b.Block, sig.Commit}, nil
			}
			err = e
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	return decision{}, fmt.Errorf("height %d unavailable: %v", h, last)
}

type workload struct {
	keys           [4]*mldsa65.PrivateKey
	point          utxo.Outpoint
	owner, seq     int
	allowAlternate bool
}

func (w *workload) init(dir string, s qledger.State) error {
	for i, v := range s.Validators() {
		seed, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("slot%d.seed", i)))
		if err != nil || len(seed) != mldsa65.SeedSize {
			return mismatch
		}
		raw := [mldsa65.SeedSize]byte(seed)
		pub, key := mldsa65.NewKeyFromSeed(&raw)
		if utxo.OwnerID([mldsa65.PublicKeySize]byte(pub.Bytes())) != v.Owner {
			return mismatch
		}
		w.keys[i] = key
	}
	n := s.NetworkID()
	w.point.TxID = sha256.Sum256(append(append([]byte("QBTC/QNR2/grant\x00"), n[:]...), 0, 0, 0, 0))
	return nil
}

func (w *workload) next(db *qledger.Store) ([]byte, error) {
	s, _ := db.Tip()
	w.seq++
	if w.seq%5 == 0 {
		c := s.Counters()
		for off := 0; off < 4; off++ {
			i := (w.seq/5 - 1 + off) % 4
			e, err := s.Totals().Rewards[i].Add(c.Fees[i])
			if err != nil {
				return nil, err
			}
			credit, err := e.Sub(c.Redeemed[i])
			if err != nil {
				return nil, err
			}
			if w.allowAlternate && credit.Cmp(utxo.AmountFromUint64(1)) <= 0 {
				continue
			}
			return qclaims.Sign(w.keys[i], s.NetworkID(), byte(i), c.Redeemed[i], e)
		}
		return nil, errors.New("no claimable credit")
	}
	coin, err := db.Lookup(w.point)
	if err != nil {
		return nil, err
	}
	to := (w.owner + 1) % 4
	fee := utxo.AmountFromUint64(uint64(8 * (1 + w.seq%4)))
	tx, err := qledger.SignOne(w.keys[w.owner], s.NetworkID(), w.point, coin, s.Validators()[to].Owner, fee)
	if err != nil {
		return nil, err
	}
	body := tx[:len(tx)-mldsa65.PublicKeySize-mldsa65.SignatureSize]
	w.point.TxID = sha256.Sum256(append([]byte("QBTC/QNR2/tx\x00"), body...))
	w.owner = to
	return tx, nil
}

type sample struct {
	SentNS                      *int64 `json:",omitempty"`
	ConfirmedNS                 *int64 `json:",omitempty"`
	SignedAfter                 int64  `json:",omitempty"`
	SentMS                      *int64 `json:",omitempty"`
	Kind                        string
	Hash                        string
	Height                      int64
	Submitted                   time.Time
	InclusionMS, ConfirmationMS int64
}

func validDuration(d time.Duration, soak bool) bool {
	if soak {
		return d == 90*time.Second || d == 24*time.Hour
	}
	return d >= 10*time.Second && d <= 2*time.Hour
}

// The block store can expose H before CheckTx sees its published state.
// This gate is only for admission. It never authenticates execution.
func waitForPublication(c interface {
	ABCIInfo(context.Context) (*ctypes.ResultABCIInfo, error)
}, height int64, root utxo.Hash) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for {
		st, err := c.ABCIInfo(ctx)
		if err != nil {
			return err
		}
		if st == nil || st.Response.LastBlockHeight < 0 {
			return mismatch
		}
		if st.Response.LastBlockHeight >= height {
			if st.Response.LastBlockHeight == height && !bytes.Equal(st.Response.LastBlockAppHash, root[:]) {
				return mismatch
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (r *replay) live(dir string, args []string, mode string) ([]byte, error) {
	soak := mode == "soak"
	if len(args) != 3 {
		return nil, errors.New("expected private coordinator directory, subnet and duration")
	}
	duration, err := time.ParseDuration(args[2])
	if err != nil || !validDuration(duration, soak) {
		return nil, mismatch
	}
	observer, err := endpoint(args[1], 4)
	if err != nil {
		return nil, err
	}
	w := workload{allowAlternate: mode == "retention"}
	s, _ := r.db.Tip()
	if err = w.init(args[0], s); err != nil {
		return nil, err
	}
	archive, err := os.OpenFile(filepath.Join(dir, "blocks.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer archive.Close()
	stats, err := os.OpenFile(filepath.Join(dir, "transactions.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer stats.Close()
	var start, sent, lastTry time.Time
	retry := 8 * time.Second
	if soak {
		retry = 30 * time.Second
	}
	var pending []byte
	var rec sample
	for h := int64(1); ; h++ {
		d, err := fetch(observer, h)
		if err != nil {
			return nil, err
		}
		b, err := r.check(d)
		if err != nil {
			return nil, fmt.Errorf("height %d: %w", h, err)
		}
		// Use the same instant for the signed confirmation and the
		// deadline decision. Console timestamps can slew in a VM.
		observed := time.Now()
		if rec.Height != 0 {
			rec.ConfirmationMS = observed.Sub(sent).Milliseconds()
			if mode == "retention" {
				ns := observed.Sub(start).Nanoseconds()
				rec.ConfirmedNS = &ns
			}
			if err = json.NewEncoder(stats).Encode(rec); err != nil {
				return nil, err
			}
			rec = sample{}
			pending = nil
		}
		if !start.IsZero() && observed.Sub(start) >= duration && pending == nil {
			if len(b.Transactions) != 0 {
				return nil, mismatch
			}
			elapsed := time.Since(start)
			report, err := r.finish(dir, args[1], d)
			if err == nil && soak {
				err = os.WriteFile(filepath.Join(dir, "soak-duration-ms"), []byte(fmt.Sprint(elapsed.Milliseconds())), 0600)
			}
			return report, err
		}
		if err = r.apply(b, d); err != nil {
			return nil, fmt.Errorf("apply %d: %w", h, err)
		}
		raw, err := cmtjson.Marshal(d)
		if err != nil {
			return nil, err
		}
		if _, err = archive.Write(append(raw, '\n')); err != nil {
			return nil, err
		}
		if len(b.Transactions) > 0 {
			if len(b.Transactions) != 1 || !bytes.Equal(b.Transactions[0], pending) {
				return nil, fmt.Errorf("unexpected transfer at %d", h)
			}
			rec.Height = h
			rec.InclusionMS = time.Since(sent).Milliseconds()
			continue
		}
		if pending == nil {
			if start.IsZero() {
				st, err := observer.Status(context.Background())
				if err != nil {
					return nil, err
				}
				if st.SyncInfo.LatestBlockHeight > h || st.SyncInfo.CatchingUp {
					continue
				}
				start = time.Now()
				if err = os.WriteFile(filepath.Join(dir, "started"), []byte(start.UTC().Format(time.RFC3339Nano)), 0600); err != nil {
					return nil, err
				}
			}
			if soak && duration == 24*time.Hour && time.Since(sent) < 30*time.Second {
				continue
			}
			_, root := r.db.Tip()
			if err = waitForPublication(observer, h, root); err != nil {
				return nil, err
			}
			pending, err = w.next(r.db)
			if err != nil {
				return nil, err
			}
			sent = time.Now()
			hash := sha256.Sum256(pending)
			rec = sample{Kind: "transfer", Hash: hex.EncodeToString(hash[:]), Submitted: sent.UTC()}
			if mode == "retention" {
				offset := sent.Sub(start).Nanoseconds()
				rec.SentNS = &offset
			}
			if soak {
				offset := sent.Sub(start).Milliseconds()
				rec.SentMS = &offset
				rec.SignedAfter = h
			}
			if bytes.HasPrefix(pending, []byte(qclaims.Magic)) {
				rec.Kind = "claim"
			}
			lastTry = time.Time{}
		}
		if time.Since(sent) > 90*time.Second {
			return nil, fmt.Errorf("transaction %d timed out", w.seq)
		}
		if time.Since(lastTry) > retry {
			lastTry = time.Now()
			resp, err := observer.BroadcastTxSync(context.Background(), pending)
			if err != nil {
				fmt.Fprintln(os.Stderr, "broadcast retry", err)
				continue
			}
			if resp.Code != 0 {
				return nil, fmt.Errorf("transaction %d rejected: %d %s", w.seq, resp.Code, resp.Log)
			}
		}
	}
}

func status(subnet string) error {
	heights := [5]int64{}
	for i := range heights {
		c, err := endpoint(subnet, i)
		if err != nil {
			return err
		}
		st, err := c.Status(context.Background())
		if err == nil && !st.SyncInfo.CatchingUp {
			heights[i] = st.SyncInfo.LatestBlockHeight
		}
	}
	return json.NewEncoder(os.Stdout).Encode(heights)
}

func (r *replay) finish(dir, subnet string, d decision) ([]byte, error) {
	h := d.Block.Height
	for i := 0; i < 5; i++ {
		c, err := endpoint(subnet, i)
		if err != nil {
			return nil, err
		}
		other, err := fetch(c, h)
		if err != nil {
			return nil, err
		}
		if _, err = r.check(other); err != nil || !bytes.Equal(other.Block.Hash(), d.Block.Hash()) {
			return nil, fmt.Errorf("node %d: %w", i, mismatch)
		}
		if err = save(filepath.Join(dir, fmt.Sprintf("node%d.json", i)), other); err != nil {
			return nil, err
		}
	}
	// All live RPC work is complete. The controller can stop the nodes
	// before the private audit so a slow replay cannot age out H+1.
	if r.sustainedSeconds != 0 {
		if err := os.WriteFile(filepath.Join(dir, "collected"), nil, 0600); err != nil {
			return nil, err
		}
	}
	return r.report(d.Block.Hash())
}
