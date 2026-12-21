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
	s.mu.Lock()
	defer s.mu.Unlock()
	var root utxo.Hash
	if s.failure != nil {
		return root, s.failure
	}
	err := s.db.View(func(tx *bolt.Tx) error {
		if err := s.pinned(tx); err != nil {
			return err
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
		copy(root[:], raw[:32])
		return nil
	})
	return root, err
}
