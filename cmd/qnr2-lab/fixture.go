package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

var fixtureGenesis = time.Date(2000, 2, 29, 0, 0, 0, 0, time.UTC)
var fixtureDeadline = time.Date(2100, 2, 28, 0, 0, 0, 0, time.UTC)

// These are public test keys. Never use them for validator signatures.
func fixturePayout(slot byte) (utxo.Hash, *mldsa65.PrivateKey) {
	seed := sha256.Sum256(append([]byte("QBTC/QNR2/fixture-owner\x00"), slot))
	pk, sk := mldsa65.NewKeyFromSeed(&seed)
	var key [mldsa65.PublicKeySize]byte
	pk.Pack(&key)
	return utxo.OwnerID(key), sk
}

func manifest(keys [][]byte) ([]byte, error) {
	if len(keys) != 4 {
		return nil, utxo.ErrGenesis
	}
	var owners [4]utxo.Hash
	for i := range owners {
		owners[i], _ = fixturePayout(byte(i))
	}
	var ordered [4]ml.PubKey
	for i, raw := range keys {
		pk, err := ml.NewPubKeyFromBytes(raw)
		if err != nil || slices.Contains(owners[:], utxo.OwnerID([ml.PubKeySize]byte(raw))) {
			return nil, utxo.ErrGenesis
		}
		ordered[i] = pk
	}
	slices.SortFunc(ordered[:], func(x, y ml.PubKey) int { return bytes.Compare(x.Address(), y.Address()) })
	nonce := sha256.Sum256(bytes.Join(keys, nil))
	le := binary.LittleEndian
	raw := append([]byte("QNR2"), nonce[:]...)
	raw = le.AppendUint64(raw, uint64(fixtureGenesis.Unix()))
	for i, pk := range ordered {
		if i > 0 && bytes.Equal(ordered[i-1].Address(), pk.Address()) {
			return nil, utxo.ErrGenesis
		}
		raw = append(raw, pk.Bytes()...)
		raw = le.AppendUint64(raw, 1)
		raw = append(raw, owners[i][:]...)
	}
	raw = le.AppendUint32(raw, 1)
	raw = append(raw, byte(issuance.Mining))
	raw = le.AppendUint64(raw, 1000)
	raw = le.AppendUint64(raw, 0)
	raw = append(raw, owners[0][:]...)
	return le.AppendUint64(raw, 1), nil
}

func fixtureHash(network, parent utxo.Hash, b qledger.Block) utxo.Hash {
	le := binary.LittleEndian
	raw := append([]byte("QBTC/QNR2/fixture-block\x00"), network[:]...)
	raw = append(raw, parent[:]...)
	raw = le.AppendUint64(raw, uint64(b.Height))
	raw = le.AppendUint64(raw, uint64(b.Time.Unix()))
	raw = le.AppendUint32(raw, uint32(b.Time.Nanosecond()))
	raw = le.AppendUint32(raw, uint32(len(b.Votes)))
	for _, v := range b.Votes {
		raw = append(raw, v.Address[:]...)
		raw = le.AppendUint64(raw, uint64(v.Power))
		raw = append(raw, byte(v.Flag))
	}
	raw = le.AppendUint32(raw, uint32(len(b.Transactions)))
	for _, tx := range b.Transactions {
		raw = le.AppendUint32(raw, uint32(len(tx)))
		raw = append(raw, tx...)
	}
	return sha256.Sum256(raw)
}

func fixturePoint(label string, body []byte) utxo.Outpoint {
	return utxo.Outpoint{TxID: sha256.Sum256(append([]byte("QBTC/QNR2/"+label+"\x00"), body...))}
}

func fixtureTx(h int64, s qledger.State, db *qledger.Store) ([]byte, error) {
	n := s.NetworkID()
	validators := s.Validators()
	a := utxo.AmountFromUint64
	_, sk := fixturePayout(0)
	grant := fixturePoint("grant", append(n[:], 0, 0, 0, 0))
	switch h {
	case 1:
		c, err := db.Lookup(grant)
		if err != nil {
			return nil, err
		}
		return qledger.SignOne(sk, n, grant, c, validators[1].Owner, a(8))
	case 3:
		return qclaims.Sign(sk, n, 0, a(0), a(100))
	case 4:
		raw, err := qclaims.Sign(sk, n, 0, a(0), a(100))
		if err != nil {
			return nil, err
		}
		p := fixturePoint("claim-id", raw[:len(raw)-mldsa65.PublicKeySize-mldsa65.SignatureSize])
		c, err := db.Lookup(p)
		if err != nil {
			return nil, err
		}
		return qledger.SignOne(sk, n, p, c, validators[2].Owner, a(15))
	case 7:
		// Recreate only the known H1 body to derive its point. Spend the
		// authenticated coin from the parent, never the fixture value.
		first := qledger.Coin{Value: a(1000), Owner: validators[0].Owner, First: 1}
		raw, err := qledger.SignOne(sk, n, grant, first, validators[1].Owner, a(8))
		if err != nil {
			return nil, err
		}
		p := fixturePoint("tx", raw[:len(raw)-mldsa65.PublicKeySize-mldsa65.SignatureSize])
		c, err := db.Lookup(p)
		if err != nil {
			return nil, err
		}
		_, sender := fixturePayout(1)
		return qledger.SignOne(sender, n, p, c, validators[3].Owner, a(16))
	case 8:
		target, err := s.Totals().Rewards[0].Add(s.Counters().Fees[0])
		if err != nil {
			return nil, err
		}
		return qclaims.Sign(sk, n, 0, a(100), target)
	}
	return nil, nil
}

func block(keys [][]byte, db *qledger.Store) (qledger.Block, error) {
	m, err := manifest(keys)
	if err != nil {
		return qledger.Block{}, err
	}
	s, parent := db.Tip()
	if sha256.Sum256(append([]byte("QBTC/QNR2/network\x00"), m...)) != s.NetworkID() {
		return qledger.Block{}, utxo.ErrNetwork
	}
	h := s.Height() + 1
	if h < 1 || h > 8 {
		return qledger.Block{}, utxo.ErrHeight
	}
	b := qledger.Block{Height: h, Time: fixtureGenesis.Add(time.Duration(h-1) * time.Second)}
	if h >= 5 {
		b.Time = fixtureDeadline.Add(time.Duration(h-6) * time.Second)
	}
	if h > 1 {
		missing := sha256.Sum256(keys[3])
		for _, v := range s.Validators() {
			flag := types.BlockIDFlagCommit
			if h >= 4 && h <= 6 && v.Address == [20]byte(missing[:20]) {
				flag = types.BlockIDFlagAbsent
			}
			b.Votes = append(b.Votes, issuance.Vote{Address: v.Address, Power: v.Power, Flag: flag})
		}
	}
	raw, err := fixtureTx(h, s, db)
	if err != nil {
		return qledger.Block{}, err
	}
	if raw != nil {
		b.Transactions = [][]byte{raw}
	}
	b.Hash = fixtureHash(s.NetworkID(), parent, b)
	return b, nil
}
