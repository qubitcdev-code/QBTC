package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	rpc "github.com/cometbft/cometbft/rpc/client/http"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

type receipt struct {
	Index                           int
	Hash                            string
	Fee                             uint64
	SentUS, AckUS                   int64
	Status                          string
	Height, IncludedUS, ConfirmedUS int64
}

const confirmationDrain = 150 * time.Second
const broadcastSlots = 32

// A fetch can finish the last batch after the drain deadline. Check the
// recorded confirmation times independently of the later worker join.
func checkHighRateDrain(rows []receipt, window, elapsed time.Duration) error {
	end := elapsed.Microseconds()
	if end < window.Microseconds() || end > (window+180*time.Second).Microseconds() {
		return errors.New("worker join outside the receipt deadline")
	}
	limit := (window + confirmationDrain).Microseconds()
	for i := range rows {
		if rows[i].ConfirmedUS > limit || rows[i].ConfirmedUS > end {
			return fmt.Errorf("transaction %d missed the confirmation deadline", i)
		}
		if rows[i].AckUS > end {
			return fmt.Errorf("transaction %d acknowledged after the worker join", i)
		}
	}
	return nil
}

func (w *workload) presign(db *qledger.Store, n int) ([][]byte, []receipt, error) {
	s, _ := db.Tip()
	net := s.NetworkID()
	txs := make([][]byte, n)
	rows := make([]receipt, n)
	for i := range txs {
		id := sha256.Sum256(binary.LittleEndian.AppendUint32(append([]byte("QBTC/QNR2/grant\x00"), net[:]...), uint32(i)))
		p := utxo.Outpoint{TxID: id}
		coin, err := db.Lookup(p)
		if err != nil {
			return nil, nil, err
		}
		fee := uint64(8) << (i % 3)
		txs[i], err = qledger.SignOne(w.keys[0], net, p, coin, s.Validators()[1+i%3].Owner, utxo.AmountFromUint64(fee))
		if err != nil {
			return nil, nil, err
		}
		hash := sha256.Sum256(txs[i])
		rows[i] = receipt{Index: i, Hash: hex.EncodeToString(hash[:]), Fee: fee}
	}
	return txs, rows, nil
}

// The scheduler writes admission fields only. The replay loop owns the
// inclusion fields. Join every worker before serializing receipts.
func offer(ctx context.Context, c *rpc.HTTP, start time.Time, rate int, lanes []chan []byte, rows []receipt) error {
	slots := make(chan struct{}, broadcastSlots)
	var wg sync.WaitGroup
	defer wg.Wait()
	for i := range rows {
		due := start.Add(time.Second * time.Duration(i) / time.Duration(rate))
		if delay := time.Until(due); delay > 0 {
			time.Sleep(delay)
		}
		// A ready lane contains exactly one spend, published by the replay
		// loop. Never stall the offer clock to wait for an unconfirmed output.
		var tx []byte
		select {
		case tx = <-lanes[i%len(lanes)]:
		default:
			return fmt.Errorf("no confirmed input for transfer %d", i)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case slots <- struct{}{}:
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			row := &rows[i]
			row.SentUS = time.Since(start).Microseconds()
			result, err := c.BroadcastTxSync(ctx, tx)
			row.AckUS = time.Since(start).Microseconds()
			switch {
			case err != nil || result == nil:
				row.Status = "unknown"
			case result.Code != 0:
				row.Status = "rejected"
			case !bytes.Equal(result.Hash, txHash(tx)):
				row.Status = "mismatch"
			default:
				row.Status = "admitted"
			}
		}()
	}
	return nil
}

func txHash(tx []byte) []byte { h := sha256.Sum256(tx); return h[:] }

func (r *replay) bench(dir string, args []string) ([]byte, error) {
	if len(args) != 4 {
		return nil, mismatch
	}
	rate, e1 := strconv.Atoi(args[2])
	seconds, e2 := strconv.Atoi(args[3])
	if rate*seconds != r.grants || e1 != nil || e2 != nil || (rate != 10 && rate != 50 && rate != 100) || (seconds != 5 && seconds != 30) {
		return nil, mismatch
	}
	return r.measure(dir, args[0], args[1], rate, seconds)
}

func (r *replay) measure(dir, keys, subnet string, rate, seconds int) (report []byte, failure error) {
	observer, err := endpoint(subnet, 4)
	if err != nil {
		return nil, err
	}
	sender, err := endpoint(subnet, 4)
	if err != nil {
		return nil, err
	}
	var w workload
	s, _ := r.db.Tip()
	if err = w.init(keys, s); err != nil {
		return nil, err
	}
	txs, initial, err := w.presign(r.db, r.grants)
	if err != nil {
		return nil, err
	}
	rows := make([]receipt, rate*seconds)
	copy(rows, initial)
	for i := len(initial); i < len(rows); i++ {
		rows[i].Index = i
	}
	index := make(map[string]int, len(initial))
	lanes := make([]chan []byte, len(initial))
	for i, row := range initial {
		index[row.Hash] = i
		lanes[i] = make(chan []byte, 1)
		lanes[i] <- txs[i]
	}
	archive, err := os.OpenFile(filepath.Join(dir, "blocks.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer archive.Close()
	var start time.Time
	done := make(chan struct{})
	var offerErr error
	ctx, cancel := context.WithCancel(context.Background())
	saved := false
	defer func() {
		cancel()
		if !start.IsZero() {
			<-done
			if !saved {
				for i := range rows {
					if rows[i].Status == "" {
						rows[i].Status = "unsent"
					}
				}
				failure = errors.Join(failure, writeReceipts(dir, rows, rate, seconds, time.Since(start), r.db.ResidentIndex()))
			}
		}
	}()
	var pending []int
	confirmed := 0
	window := time.Duration(seconds) * time.Second
	for h := int64(1); ; h++ {
		d, err := fetch(observer, h)
		if err != nil {
			return nil, err
		}
		b, err := r.check(d)
		if err != nil {
			return nil, err
		}
		if !start.IsZero() {
			now := time.Since(start)
			select {
			case <-done:
				if offerErr != nil {
					return nil, offerErr
				}
			default:
			}
			for pos, i := range pending {
				rows[i].ConfirmedUS = now.Microseconds()
				confirmed++
				next := i + r.grants
				if next < len(rows) {
					raw, row, err := w.follow(r.db, r.prev.Txs[pos], next, r.grants)
					if err != nil {
						return nil, err
					}
					rows[next] = row
					index[row.Hash] = next
					select {
					case lanes[i%r.grants] <- raw:
					default:
						return nil, mismatch
					}
				}
			}
			pending = nil
			if now >= window && (confirmed == len(rows) || now > window+confirmationDrain) {
				if confirmed != len(rows) {
					return nil, fmt.Errorf("drain incomplete: %d/%d", confirmed, len(rows))
				}
				<-done
				elapsed := time.Since(start)
				saved = true
				if err = writeReceipts(dir, rows, rate, seconds, elapsed, r.db.ResidentIndex()); err != nil {
					return nil, err
				}
				if rate == highRate {
					if err := checkHighRateDrain(rows, window, elapsed); err != nil {
						return nil, err
					}
				}
				for _, row := range rows {
					if row.Status != "admitted" && (r.sustainedSeconds != 0 || row.Status != "unknown") {
						return nil, fmt.Errorf("transaction %d: %s", row.Index, row.Status)
					}
				}
				if len(b.Transactions) > 0 {
					return nil, fmt.Errorf("drain incomplete: %d/%d", confirmed, len(rows))
				}
				return r.finish(dir, subnet, d)
			}
		}
		if err = r.apply(b, d); err != nil {
			return nil, err
		}
		for _, raw := range b.Transactions {
			hash := hex.EncodeToString(txHash(raw))
			i, ok := index[hash]
			delete(index, hash)
			if !ok || rows[i].Height != 0 || start.IsZero() {
				return nil, mismatch
			}
			rows[i].Height = h
			rows[i].IncludedUS = time.Since(start).Microseconds()
			pending = append(pending, i)
		}
		raw, err := cmtjson.Marshal(d)
		if err != nil {
			return nil, err
		}
		if _, err = archive.Write(append(raw, '\n')); err != nil {
			return nil, err
		}
		if start.IsZero() {
			st, err := observer.Status(ctx)
			if err != nil {
				return nil, err
			}
			if st.SyncInfo.LatestBlockHeight > h || st.SyncInfo.CatchingUp {
				continue
			}
			t := time.Now()
			if err = os.WriteFile(filepath.Join(dir, "started"), []byte(t.UTC().Format(time.RFC3339Nano)), 0600); err != nil {
				return nil, err
			}
			start = t
			go func() {
				defer close(done)
				offerErr = offer(ctx, sender, start, rate, lanes, rows)
			}()
		}
	}
}

func writeReceipts(dir string, rows []receipt, rate, seconds int, elapsed time.Duration, resident bool) error {
	f, err := os.OpenFile(filepath.Join(dir, "transactions.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, row := range rows {
		if err = enc.Encode(row); err != nil {
			f.Close()
			return err
		}
	}
	if err = f.Close(); err != nil {
		return err
	}
	metadata := map[string]any{"rate": rate, "seconds": seconds, "elapsed_us": elapsed.Microseconds()}
	if rate == highRate {
		metadata["target_tps"] = 200
		metadata["lanes"] = highLanes
	}
	if resident {
		metadata["resident_index"] = true
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "benchmark.json"), data, 0600)
}
