package qledger

import (
	"runtime"
	"sync"

	utxo "github.com/qubitcdev-code/QBTC"
)

const parallelReplayThreshold = 32

// Only the ordered memory replay owns this workspace. Each entry owns its
// witness even if the transaction decoder reuses storage. Never retain a
// pointer to an input, a database page or the reader's journal buffers.
type replaySpend struct {
	owner, message utxo.Hash
	witness        utxo.Witness
}

type replayChecks struct {
	pending []replaySpend
}

func (r *replayChecks) forBlock(count int) *replayChecks {
	if r == nil || count < parallelReplayThreshold || runtime.GOMAXPROCS(0) < 2 {
		return nil
	}
	return r
}

func (r *replayChecks) stage(owner, message utxo.Hash, w *utxo.Witness) error {
	if len(r.pending) >= utxo.MaxBlockInputs {
		return utxo.ErrBlockLimit
	}
	if r.pending == nil {
		r.pending = make([]replaySpend, 0, utxo.MaxBlockInputs)
	}
	r.pending = append(r.pending, replaySpend{owner, message, *w})
	return nil
}

func verifyReplaySpends(group []replaySpend) bool {
	verified := 0
	for i := range group {
		p := &group[i]
		if decodedSpenders.verify(p.owner, p.message, &p.witness) {
			verified++
		}
	}
	return verified == len(group)
}

// finish checks all staged inputs, including the prefix of a transaction
// whose preparation stopped on a later error. Only verification runs on
// the helper. Join it before reusing any slots or advancing the tree.
func (r *replayChecks) finish() bool {
	jobs := r.pending
	var valid bool
	if len(jobs) < parallelReplayThreshold {
		valid = verifyReplaySpends(jobs)
	} else {
		first, last := jobs[:len(jobs)/2], jobs[len(jobs)/2:]
		var group sync.WaitGroup
		var left bool
		group.Go(func() { left = verifyReplaySpends(first) })
		right := verifyReplaySpends(last)
		group.Wait()
		valid = left && right
	}
	clear(jobs)
	r.pending = jobs[:0]
	return valid
}
