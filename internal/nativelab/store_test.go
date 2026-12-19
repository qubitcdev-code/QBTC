package nativelab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	engine "github.com/cometbft/cometbft/state"
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

func openTest(t *testing.T, path string) *Store {
	t.Helper()
	v, _ := fixture(t)
	s, err := Open(path, decode(t, v.Manifest))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func request(t *testing.T, s *Store, h int) *abci.RequestFinalizeBlock {
	t.Helper()
	v, g := fixture(t)
	b := block(t, v, g, h)
	r := &abci.RequestFinalizeBlock{Height: b.Height, Hash: b.Hash[:], Time: b.Time.UTC(), Txs: b.Transactions, NextValidatorsHash: bytes.Clone(s.setHash), ProposerAddress: bytes.Clone(g.validators[0].Address[:])}
	for _, vote := range b.Votes {
		r.DecidedLastCommit.Votes = append(r.DecidedLastCommit.Votes, abci.VoteInfo{Validator: abci.Validator{Address: vote.Address[:], Power: vote.Power}, BlockIdFlag: cmt.BlockIDFlag(vote.Flag)})
	}
	return r
}

func verifyState(t *testing.T, s *Store, h int) {
	t.Helper()
	got, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	v, want := fixture(t)
	for i := 1; i <= h; i++ {
		want, err = want.Apply(block(t, v, want, i))
		if err != nil {
			t.Fatal(err)
		}
	}
	if got.Height() != int64(h) || got.AppHash() != utxo.Hash(decode(t, v.States[h].App)) || got.Totals() != want.Totals() || len(got.coins) != len(want.coins) || got.audit() != nil {
		t.Fatal("durable state mismatch", h)
	}
	for p, c := range want.coins {
		if coin, ok := got.Lookup(p); !ok || coin != c {
			t.Fatal("wrong output", p)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func initTest(t *testing.T, s *Store) {
	t.Helper()
	h, err := s.InitChain(s.genesis.NetworkID())
	must(t, err)
	if h != s.genesis.AppHash() {
		t.Fatal("initial hash")
	}
}

func finalize(t *testing.T, s *Store, h int) {
	t.Helper()
	r := request(t, s, h)
	res, err := s.Finalize(r)
	must(t, err)
	var vectors struct {
		States []struct {
			Request string `json:"request_sha256"`
			App     string `json:"app_hash"`
			Results string `json:"results_hash"`
		}
	}
	data, err := os.ReadFile("../../docs/protocol/testdata/native-v1/vectors.json")
	must(t, err)
	must(t, json.Unmarshal(data, &vectors))
	raw, err := r.Marshal()
	must(t, err)
	a := vectors.States[h]
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != a.Request || !bytes.Equal(res.AppHash, decode(t, a.App)) || !bytes.Equal(engine.TxResultsHash(res.TxResults), decode(t, a.Results)) {
		t.Fatal("request, response or result mismatch", h)
	}
	// A caller must never obtain a writable reference into the replay cache.
	res.AppHash[0] ^= 1
	r.Hash[0] ^= 1
}

func TestStoreReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qnr.db")
	s := openTest(t, path)
	if _, err := s.Snapshot(); !errors.Is(err, utxo.ErrUninitialized) {
		t.Fatal(err)
	}
	if _, err := s.InitChain(utxo.Hash{}); err == nil {
		t.Fatal("foreign initialization")
	}
	initTest(t, s)
	initTest(t, s)
	for h := 1; h <= 3; h++ {
		finalize(t, s, h)
		finalize(t, s, h)
		verifyState(t, s, h-1)
		if h == 2 {
			for _, change := range []func(*abci.RequestFinalizeBlock){
				func(r *abci.RequestFinalizeBlock) { r.Time = r.Time.Add(time.Nanosecond) },
				func(r *abci.RequestFinalizeBlock) { r.Hash[0] ^= 1 },
				func(r *abci.RequestFinalizeBlock) { r.DecidedLastCommit.Votes[3].BlockIdFlag = cmt.BlockIDFlagCommit },
				func(r *abci.RequestFinalizeBlock) { r.DecidedLastCommit.Round++ },
				func(r *abci.RequestFinalizeBlock) { r.Txs = [][]byte{{1}} },
				func(r *abci.RequestFinalizeBlock) { r.Misbehavior = []abci.Misbehavior{{Height: 1, Time: r.Time}} },
			} {
				r := request(t, s, h)
				change(r)
				if _, err := s.Finalize(r); !errors.Is(err, errConflict) {
					t.Fatal("pending conflict", err)
				}
			}
		}
		must(t, s.Commit())
		must(t, s.Commit())
		must(t, s.Close())
		s = openTest(t, path)
		verifyState(t, s, h)
		finalize(t, s, h)
		must(t, s.Commit())
		changed := request(t, s, h)
		changed.Time = changed.Time.Add(time.Nanosecond)
		if _, err := s.Finalize(changed); !errors.Is(err, errConflict) {
			t.Fatal("durable conflict", err)
		}
		verifyState(t, s, h)
	}
	must(t, s.Close())
}

func TestStoreIsolation(t *testing.T) {
	v, _ := fixture(t)
	manifest := decode(t, v.Manifest)
	path := filepath.Join(t.TempDir(), "qnr.db")
	s := openTest(t, path)
	initTest(t, s)
	finalize(t, s, 1)
	must(t, s.Close())
	s = openTest(t, path)
	verifyState(t, s, 0)
	finalize(t, s, 1)
	must(t, s.Commit())
	must(t, s.Close())
	before, err := os.ReadFile(path)
	must(t, err)
	manifest[4] ^= 1
	if _, err := Open(path, manifest); err == nil {
		t.Fatal("accepted foreign network")
	}
	after, err := os.ReadFile(path)
	must(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("modified foreign storage")
	}
	manifest[4] ^= 1
	for _, key := range [][]byte{head, heightKey(1)} {
		bad := filepath.Join(t.TempDir(), "corrupt.db")
		must(t, os.WriteFile(bad, before, 0600))
		db, err := bolt.Open(bad, 0600, nil)
		must(t, err)
		must(t, db.Update(func(tx *bolt.Tx) error {
			b := tx.Bucket(bucket)
			value := bytes.Clone(b.Get(key))
			value[len(value)-1] ^= 1
			return b.Put(key, value)
		}))
		must(t, db.Close())
		if _, err := Open(bad, manifest); !errors.Is(err, errStore) {
			t.Fatal("accepted corrupt data", err)
		}
	}
}

func TestStoreProcessDeath(t *testing.T) {
	if os.Getenv("QNR1_TEST_CHILD") == "yes" {
		// Parent supplies an isolated temporary directory. No live node uses this hook.
		path := os.Getenv("QNR1_TEST_PATH")
		s := openTest(t, path)
		prior, err := s.Snapshot()
		must(t, err)
		finalize(t, s, int(prior.Height()+1))
		point := os.Getenv("QNR1_TEST_POINT")
		switch point {
		case "pending":
		case "committed":
			must(t, s.Commit())
		default:
			t.Fatal("invalid crash point", point)
		}
		must(t, os.WriteFile(path+".phase", []byte(point), 0600))
		must(t, syscall.Kill(os.Getpid(), syscall.SIGKILL))
		// Signal delivery can follow the syscall return. The parent checks
		// the exit signal and rejects its own deadline killing this child.
		time.Sleep(time.Minute) // Longer than the parent's timeout.
		t.Fatal("child survived SIGKILL")
	}
	for _, height := range []int{2, 3} {
		for _, point := range []string{"pending", "committed"} {
			t.Run(fmt.Sprintf("h%d/%s", height, point), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "qnr.db")
				s := openTest(t, path)
				initTest(t, s)
				for i := 1; i < height; i++ {
					finalize(t, s, i)
					must(t, s.Commit())
				}
				must(t, s.Close())
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStoreProcessDeath$")
				cmd.Env = append(os.Environ(), "QNR1_TEST_CHILD=yes", "QNR1_TEST_PATH="+path, "QNR1_TEST_POINT="+point)
				deadline, _ := ctx.Deadline()
				out, err := cmd.CombinedOutput()
				if !time.Now().Before(deadline) || ctx.Err() != nil {
					t.Fatalf("child missed crash deadline: %v %s", err, out)
				}
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
					t.Fatalf("expected SIGKILL: %v %s", err, out)
				}
				if got, err := os.ReadFile(path + ".phase"); err != nil || string(got) != point {
					t.Fatal("missing or incorrect crash marker", err)
				}
				s = openTest(t, path)
				durable := height - 1
				if point == "committed" {
					durable++
				}
				verifyState(t, s, durable)
				finalize(t, s, height)
				must(t, s.Commit())
				verifyState(t, s, height)
				for i := height + 1; i <= 3; i++ {
					finalize(t, s, i)
					must(t, s.Commit())
				}
				verifyState(t, s, 3)
				state, err := s.Snapshot()
				must(t, err)
				t.Logf("SIGKILL height=%d point=%s durable=%d final=%x fees=%s rewards=%v", height, point, durable, state.AppHash(), state.Totals().Burned, state.Totals().Rewards)
				must(t, s.Close())
			})
		}
	}
}

func TestStoreInvalidExecutionAndSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	s := openTest(t, path)
	defer s.Close()
	initTest(t, s)
	view, err := s.Snapshot()
	must(t, err)
	*view = State{}
	verifyState(t, s, 0)
	finalize(t, s, 1)
	must(t, s.Commit())
	for _, change := range []func(*abci.RequestFinalizeBlock){
		func(r *abci.RequestFinalizeBlock) { r.ProposerAddress = nil },
		func(r *abci.RequestFinalizeBlock) { r.NextValidatorsHash[0] ^= 1 },
		func(r *abci.RequestFinalizeBlock) { r.Hash = r.Hash[:31] },
		func(r *abci.RequestFinalizeBlock) { r.DecidedLastCommit.Round = -1 },
		func(r *abci.RequestFinalizeBlock) { r.DecidedLastCommit.Votes[0].BlockIdFlag += 256 },
		func(r *abci.RequestFinalizeBlock) { r.DecidedLastCommit.Votes[1].Validator.Power++ },
	} {
		r := request(t, s, 2)
		change(r)
		if _, err := s.Finalize(r); err == nil {
			t.Fatal("accepted malformed request")
		}
		must(t, s.Commit())
		verifyState(t, s, 1)
	}
	finalize(t, s, 2)
	if _, err := s.Finalize(request(t, s, 3)); !errors.Is(err, utxo.ErrHeight) {
		t.Fatal("replaced pending block")
	}
	must(t, s.Commit())
	verifyState(t, s, 2)
}

func TestStoreUncertainCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	s := openTest(t, path)
	initTest(t, s)
	finalize(t, s, 1)
	must(t, s.Commit())
	finalize(t, s, 2)
	must(t, s.db.Close())
	if err := s.Commit(); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal(err)
	}
	if _, err := s.Snapshot(); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal(err)
	}
	if _, err := s.Finalize(request(t, s, 2)); !errors.Is(err, utxo.ErrCommitUncertain) {
		t.Fatal(err)
	}
	s = openTest(t, path)
	defer s.Close()
	verifyState(t, s, 1)
	finalize(t, s, 2)
	must(t, s.Commit())
	verifyState(t, s, 2)
}

func TestHistoricalResponse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	s := openTest(t, path)
	initTest(t, s)
	var replies [][]byte
	for h := 1; h <= 3; h++ {
		res, err := s.Finalize(request(t, s, h))
		must(t, err)
		raw, err := res.Marshal()
		must(t, err)
		replies = append(replies, raw)
		if h > 1 {
			if _, err = s.Finalize(request(t, s, h-1)); !errors.Is(err, utxo.ErrHeight) {
				t.Fatal("stale finalize with pending block", err)
			}
		}
		must(t, s.Commit())
	}
	must(t, s.Close())
	s = openTest(t, path)
	defer s.Close()
	for _, h := range []int{2, 1, 2} {
		r := request(t, s, h)
		res, err := s.Finalize(r)
		must(t, err)
		raw, err := res.Marshal()
		must(t, err)
		if !bytes.Equal(raw, replies[h-1]) {
			t.Fatal("changed response", h)
		}
		res.AppHash[0] ^= 1
		must(t, s.Commit())
		r.Hash[0] ^= 1
		if _, err = s.Finalize(r); !errors.Is(err, errConflict) {
			t.Fatal("historical conflict", err)
		}
		verifyState(t, s, 3)
	}
}
