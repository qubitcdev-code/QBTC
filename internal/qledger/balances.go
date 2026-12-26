package qledger

import (
	utxo "github.com/qubitcdev-code/QBTC"
	bolt "go.etcd.io/bbolt"
)

// Balances is an explicit diagnostic full scan outside normal execution.
func (s *Store) Balances() (map[utxo.Hash]utxo.Amount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return nil, s.failure
	}
	out := make(map[utxo.Hash]utxo.Amount)
	err := s.db.View(func(tx *bolt.Tx) error {
		if err := s.pinned(tx); err != nil {
			return err
		}
		if _, err := s.tip.state.index.Audit(tx); err != nil {
			return err
		}
		if err := s.tip.state.auditFull(tx); err != nil {
			return err
		}
		return s.tip.state.index.Walk(tx, func(k, v []byte) error {
			if k[0] != 'C' {
				return nil
			}
			c, err := decodeCoin(v)
			if err != nil {
				return err
			}
			out[c.Owner], err = out[c.Owner].Add(c.Value)
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// HistoricalRoot reads a retained checkpoint after successful recovery.
// Compare it with a separately authenticated successor.
func (s *Store) HistoricalRoot(height int64) (utxo.Hash, error) {
	root, _, err := s.readCheckpoint(height, false)
	return root, err
}

// JournalCheckpoint reads the root and ordered execution digest from one
// retained row after full recovery from genesis. Compare the local digest
// with an independent replay of signed blocks.
func (s *Store) JournalCheckpoint(height int64) (root, chain utxo.Hash, err error) {
	return s.readCheckpoint(height, true)
}

func (s *Store) readCheckpoint(height int64, requireFullHistory bool) (root, chain utxo.Hash, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return root, chain, s.failure
	}
	err = s.db.View(func(tx *bolt.Tx) error {
		if err := s.pinned(tx); err != nil {
			return err
		}
		if requireFullHistory && s.base > 0 {
			return errSnapshot
		}
		if height < 0 || height > s.tip.state.height || (height > 0 && height < s.base) {
			return utxo.ErrHeight
		}
		j, err := journalFor(tx)
		if err != nil {
			return err
		}
		raw, err := j.read(height)
		if err != nil {
			return err
		}
		root, chain = utxo.Hash(raw[:32]), utxo.Hash(raw[32:64])
		// The exact tip is pinned above. Bind an older row to its slot
		// when the predecessor is retained. A valid envelope alone could
		// belong to another height. This local check does not replace
		// comparison with a signed successor or a full audit.
		if height > s.base && height < s.tip.state.height {
			previous, err := j.read(height - 1)
			if err != nil {
				return err
			}
			if journalChain(utxo.Hash(previous[32:64]), root, height, raw[64:]) != chain {
				return errStore
			}
		}
		return nil
	})
	if err != nil {
		return utxo.Hash{}, utxo.Hash{}, err
	}
	return root, chain, nil
}
