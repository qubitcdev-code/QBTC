package qledger

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math"
	"time"

	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	sm "github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/issuance"
	"github.com/qubitcdev-code/QBTC/internal/qclaims"
	bolt "go.etcd.io/bbolt"
)

const (
	snapshotMagic     = "QNR2/SNAPSHOT/1\x00"
	snapshotMagicV2   = "QNR2/SNAPSHOT/2\x00"
	maxSnapshotSize   = 32 << 20
	maxV1Records      = 1 << 18
	maxSnapshotCoins  = maxV1Records - 1 // Reserve the unique monetary header.
	minRecordSize     = 34               // One permanent ID.
	maxSnapshotHeader = 64 << 10
	maxSnapshotRow    = utxo.MaxBlockTxBytes + 1024
	stateHeaderSize   = 420
)

var errSnapshot = errors.New("invalid or untrusted QNR2 application snapshot")
var errSnapshotCapacity = errors.New("QNR2 application snapshot exceeds the 32 MiB or live coin limit")

// A consolidation can move a later state back into the v1 range.
func snapshotVersion(count uint32) string {
	if count <= maxV1Records {
		return snapshotMagic
	}
	return snapshotMagicV2
}

// Snapshot contains only detached public data. The signed header at H+1
// authenticates every coin at execution height H.
type Snapshot struct {
	Successor *types.SignedHeader
	Coins     map[utxo.Outpoint]Coin
}

// The parser borrows bounded input bytes only until reconstruction ends.
// The checkpoint and its exact journal pin own their storage.
type snapshotData struct {
	Snapshot
	base                          checkpoint
	parent                        utxo.Hash
	certificate, decision, leaves []byte
	pages                         [][]byte
}

func decodeSuccessor(raw []byte) (*types.SignedHeader, error) {
	var pb cmt.SignedHeader
	if len(raw) == 0 || len(raw) > maxSnapshotHeader || pb.Unmarshal(raw) != nil {
		return nil, errSnapshot
	}
	h, err := types.SignedHeaderFromProto(&pb)
	if err != nil || h.Header == nil || h.Commit == nil {
		return nil, errSnapshot
	}
	canonical, err := h.ToProto().Marshal()
	if err != nil || !bytes.Equal(canonical, raw) {
		return nil, errSnapshot
	}
	return h, nil
}

// The first suffix block already has a pinned decision. The host also
// checks the full block and the embedded participation before execution.
func matchSuccessor(cert []byte, b Block) error {
	h, err := decodeSuccessor(cert)
	if err != nil || h.Height != b.Height || !bytes.Equal(h.Commit.BlockID.Hash, b.Hash[:]) || !h.Time.Equal(b.Time) {
		return errSnapshot
	}
	txs := make(types.Txs, len(b.Transactions))
	for i, tx := range b.Transactions {
		txs[i] = tx
	}
	if !bytes.Equal(txs.Hash(), h.DataHash) {
		return errSnapshot
	}
	return nil
}

func snapshotField(b *bytes.Buffer, limit int) []byte {
	if b.Len() < 4 {
		return nil
	}
	n := le.Uint32(b.Next(4))
	if n == 0 || n > uint32(limit) || n > uint32(b.Len()) {
		return nil
	}
	return b.Next(int(n))
}

// Validate the count against the bounded payload before allocating leaves.
func snapshotRecordCount(raw []byte) (int, error) {
	if len(raw) < 4 || len(raw) > maxSnapshotSize {
		return 0, errSnapshot
	}
	n := le.Uint32(raw)
	if n == 0 || n > uint32((len(raw)-4)/minRecordSize) {
		return 0, errSnapshot
	}
	return int(n), nil
}

// The type byte determines both widths. Strict ordering excludes duplicates
// even when importing the tree across multiple database transactions.
func walkSnapshot(raw []byte, visit func([]byte, []byte) error) error {
	n, err := snapshotRecordCount(raw)
	if err != nil {
		return err
	}
	return walkRecords(raw[4:], n, false, visit)
}

func walkRecords(raw []byte, n int, paged bool, visit func([]byte, []byte) error) error {
	var prev []byte
	var coins uint32
	var header bool
	for range n {
		if len(raw) == 0 {
			return errSnapshot
		}
		var k, v int
		switch raw[0] {
		case 'C':
			coins++
			if coins > maxSnapshotCoins {
				return errSnapshotCapacity
			}
			k, v = 37, coinSize
		case 'H':
			header = true
			k, v = 1, stateHeaderSize
		case 'I':
			if paged {
				return errSnapshot
			}
			k, v = 33, 1
		default:
			return errSnapshot
		}
		if len(raw) < k+v || bytes.Compare(prev, raw[:k]) >= 0 {
			return errSnapshot
		}
		prev = raw[:k]
		if err := visit(prev, raw[k:k+v]); err != nil {
			return err
		}
		raw = raw[k+v:]
	}
	if !header || len(raw) != 0 {
		return errSnapshot
	}
	return nil
}

func snapshotState(g State, b Block, header []byte) (State, error) {
	if len(header) != stateHeaderSize || !bytes.Equal(g.network[:], header[:32]) ||
		int64(le.Uint64(header[32:])) != b.Height || !bytes.Equal(b.Hash[:], header[40:72]) ||
		b.Hash == (utxo.Hash{}) || le.Uint32(header[80:]) >= 1e9 {
		return State{}, errSnapshot
	}
	g.at = time.Unix(int64(le.Uint64(header[72:])), int64(le.Uint32(header[80:]))).UTC()
	if !g.at.Equal(b.Time) {
		return State{}, errSnapshot
	}
	g.height, g.block, g.changes = b.Height, b.Hash, nil
	var t issuance.Totals
	var a [21]utxo.Amount
	for i := range a {
		v, err := readAmount(header[84+16*i:])
		if err != nil {
			return State{}, errSnapshot
		}
		a[i] = v
	}
	copy(t.Issued[:], a[:6])
	t.Gross, t.Burned = a[6], a[7]
	copy(t.Rewards[:], a[8:12])
	copy(g.counters.Fees[:], a[12:16])
	copy(g.counters.Redeemed[:], a[16:20])
	g.live = a[20]
	left, err := g.counters.Outstanding(t)
	if err != nil {
		return State{}, err
	}
	total, err := g.live.Add(left)
	if err != nil {
		return State{}, err
	}
	g.ledger, err = g.ledger.Restore(g.height, g.at, b.Votes, t, total)
	if err != nil || !bytes.Equal(header, g.header()) {
		return State{}, errSnapshot
	}
	return g, nil
}

// Check format, network and block budgets even before the host supplies
// the original decision. Full execution of H needs the state at H-1, which
// remains available to the exporting node, not the portable reader.
func snapshotInputs(network utxo.Hash, txs [][]byte) error {
	remaining := utxo.MaxBlockInputs
	var claimed [4]bool
	spent := make(map[utxo.Outpoint]bool)
	for _, raw := range txs {
		if bytes.HasPrefix(raw, []byte(qclaims.Magic)) {
			if len(raw) != qclaims.WireSize || utxo.Hash(raw[4:36]) != network ||
				raw[36] >= 4 || claimed[raw[36]] {
				return errSnapshot
			}
			claimed[raw[36]] = true
			remaining--
		} else {
			inputs, err := TransferInputs(network, raw)
			if err != nil {
				return errSnapshot
			}
			for _, p := range inputs {
				if spent[p] || p.Index >= utxo.MaxOutputs {
					return errSnapshot
				}
				spent[p] = true
			}
			remaining -= len(inputs)
		}
		if remaining < 0 {
			return errSnapshot
		}
	}
	return nil
}

func decodeSnapshot(raw, manifest []byte, pin utxo.Hash, g State, collectCoins bool) (*snapshotData, error) {
	p, err := splitSnapshot(raw)
	if err != nil {
		return nil, err
	}
	return p.decode(manifest, pin, g, collectCoins)
}

func (p snapshotParts) decode(manifest []byte, pin utxo.Hash, g State, collectCoins bool) (*snapshotData, error) {
	if p.validate() != nil || pin == (utxo.Hash{}) || p.digest() != pin {
		return nil, errSnapshot
	}
	in := bytes.NewBuffer(p.base)
	want := sha256.Sum256(manifest)
	version := string(in.Next(len(snapshotMagic)))
	if version == snapshotMagicV3 {
		in.Next(8)
	}
	if !bytes.Equal(in.Next(32), want[:]) || in.Len() < 8 {
		return nil, errSnapshot
	}
	h := int64(le.Uint64(in.Next(8)))
	if h < 1 || h == math.MaxInt64 {
		return nil, errSnapshot
	}
	s := new(snapshotData)
	s.certificate = snapshotField(in, maxSnapshotHeader)
	signed, err := decodeSuccessor(s.certificate)
	if err != nil {
		return nil, err
	}
	light, err := NewLight(manifest)
	if err != nil || light.VerifyHeader(h+1, signed) != nil || in.Len() < 32 {
		return nil, errSnapshot
	}
	s.Successor = signed
	s.parent = utxo.Hash(in.Next(32))
	row := snapshotField(in, maxSnapshotRow)
	if len(row) < 64 || in.Len() < 64 || !bytes.Equal(row[:32], signed.AppHash) {
		return nil, errSnapshot
	}
	s.decision = in.Next(64)
	b, err := decodeBlock(h, row[64:])
	if err != nil || !bytes.Equal(b.Hash[:], signed.LastBlockID.Hash) || !signed.Time.After(b.Time) ||
		snapshotInputs(g.network, b.Transactions) != nil {
		return nil, errSnapshot
	}
	inputs, err := encodeBlock(b)
	if err != nil {
		return nil, err
	}
	root := utxo.Hash(signed.AppHash)
	owned, chain := record(s.parent, root, h, inputs)
	if !bytes.Equal(owned, row) || !bytes.Equal(s.decision, fingerprint(utxo.Hash(s.decision[:32]), row)) ||
		!bytes.Equal(signed.LastResultsHash, sm.TxResultsHash(response(root, len(b.Transactions)).TxResults)) {
		return nil, errSnapshot
	}
	s.leaves = in.Bytes()
	s.pages = p.pages
	if len(s.leaves) < 4 || (version != snapshotMagicV3 && version != snapshotVersion(le.Uint32(s.leaves))) {
		return nil, errSnapshot
	}
	// Only the public wallet reader needs a second copy of all live coins.
	if collectCoins {
		s.Coins = make(map[utxo.Outpoint]Coin)
	}
	var header []byte
	err = s.walk(func(k, v []byte) error {
		switch k[0] {
		case 'C':
			p := utxo.Outpoint{TxID: utxo.Hash(k[1:33]), Index: le.Uint32(k[33:])}
			c, err := decodeCoin(v)
			if err != nil || p.Index >= utxo.MaxOutputs {
				return errSnapshot
			}
			if grant := g.changes[string(k)]; grant != nil {
				if !bytes.Equal(grant, v) {
					return errSnapshot
				}
			} else if c.First > h+1 {
				return errSnapshot
			}
			if s.Coins != nil {
				s.Coins[p] = c
			}
		case 'H':
			header = v
		case 'I':
			if v[0] != 1 {
				return errSnapshot
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	st, err := snapshotState(g, b, header)
	if err != nil {
		return nil, err
	}
	s.base = checkpoint{state: st, root: root, chain: chain, row: owned}
	return s, nil
}

// ExportSnapshot publishes a canonical file for the execution immediately
// preceding successor. Record the returned digest independently.
func (a *Application) ExportSnapshot(path string, successor *types.SignedHeader) (utxo.Hash, error) {
	return a.exportSnapshot(path, successor, false)
}

// ExportPagedSnapshot selects v3 explicitly. Never promote a legacy export
// on overflow or derive the chosen format from the source database.
func (a *Application) ExportPagedSnapshot(path string, successor *types.SignedHeader) (utxo.Hash, error) {
	return a.exportSnapshot(path, successor, true)
}

func (a *Application) exportSnapshot(path string, successor *types.SignedHeader, paged bool) (utxo.Hash, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.initialized || a.fatal != nil || a.pending != nil || successor == nil || successor.Header == nil || successor.Height < 2 {
		return utxo.Hash{}, errSnapshot
	}
	s := a.store
	s.mu.Lock()
	defer s.mu.Unlock()
	h := successor.Height - 1
	if s.failure != nil || h < s.base || h > s.tip.state.height {
		return utxo.Hash{}, errSnapshot
	}
	g, err := New(s.manifest)
	if err != nil {
		return utxo.Hash{}, err
	}
	light, err := NewLight(s.manifest)
	if err != nil || light.VerifyHeader(h+1, successor) != nil {
		return utxo.Hash{}, errSnapshot
	}
	if h == s.base {
		prior, err := decodeSuccessor(s.certificate)
		if err != nil || !prior.Commit.BlockID.Equals(successor.Commit.BlockID) {
			return utxo.Hash{}, errSnapshot
		}
	}
	cert, err := successor.ToProto().Marshal()
	if err != nil || len(cert) > maxSnapshotHeader {
		return utxo.Hash{}, errSnapshot
	}
	x := snapshotExport{height: h, certificate: cert, paged: paged}
	if err = s.audit(*g, &x); err != nil {
		return utxo.Hash{}, err
	}
	pin := x.file.digest()
	// Reparse the exact bytes and authenticate the successor, monetary
	// header and checkpoint. Capture already audited the reconstructed tree.
	if _, err = x.file.decode(s.manifest, pin, *g, false); err != nil {
		return utxo.Hash{}, err
	}
	if err = x.file.publish(path); err != nil {
		return utxo.Hash{}, err
	}
	return pin, nil
}

type snapshotExport struct {
	height      int64
	certificate []byte
	paged       bool
	file        snapshotParts
}

// Capture only from the independent reconstruction of the audited source.
func (x *snapshotExport) capture(source, tree *bolt.Tx, manifest []byte, c checkpoint, parent utxo.Hash) error {
	if root, err := c.state.index.Audit(tree); err != nil || root != c.root {
		return errSnapshot
	}
	if err := c.state.auditFull(tree); err != nil {
		return err
	}
	idx := source.Bucket(decisions)
	if idx == nil {
		return errSnapshot
	}
	d := idx.Get(heightKey(x.height))
	if len(d) != 64 || !bytes.Equal(d, fingerprint(utxo.Hash(d[:32]), c.row)) {
		return errSnapshot
	}
	m := sha256.Sum256(manifest)
	raw := []byte(snapshotMagic)
	if x.paged {
		raw = make([]byte, pagedPrefixSize, pagedPrefixSize+len(m))
		copy(raw, snapshotMagicV3)
	}
	raw = append(raw, m[:]...)
	raw = le.AppendUint64(raw, uint64(x.height))
	raw = le.AppendUint32(raw, uint32(len(x.certificate)))
	raw = append(raw, x.certificate...)
	raw = append(raw, parent[:]...)
	raw = le.AppendUint32(raw, uint32(len(c.row)))
	raw = append(raw, c.row...)
	raw = append(raw, d...)
	offset := len(raw)
	raw = le.AppendUint32(raw, 0)
	var count, ids, coins uint32
	err := c.state.index.Walk(tree, func(k, v []byte) error {
		if x.paged && len(k) == 37 && k[0] == 'C' {
			coins++
			if coins > maxSnapshotCoins {
				return errPagedCapacity
			}
		}
		if x.paged && len(k) == 33 && k[0] == 'I' {
			if ids >= maxPagedIDs {
				return errPagedCapacity
			}
			if len(v) != 1 || v[0] != 1 {
				return errSnapshot
			}
			if ids%idsPerPage == 0 {
				x.file.pages = append(x.file.pages, make([]byte, 0, idPageSize))
			}
			i := len(x.file.pages) - 1
			x.file.pages[i] = append(x.file.pages[i], k[1:]...)
			ids++
			count++
			return nil
		}
		if len(k)+len(v) > maxSnapshotSize-len(raw) {
			if x.paged {
				return errPagedCapacity
			}
			return errSnapshotCapacity
		}
		count++
		raw = append(raw, k...)
		raw = append(raw, v...)
		return nil
	})
	if err != nil {
		return err
	}
	le.PutUint32(raw[offset:], count)
	if x.paged {
		le.PutUint32(raw[16:], uint32(len(raw)))
		le.PutUint32(raw[20:], ids)
	} else {
		copy(raw, snapshotVersion(count))
	}
	x.file.base = raw
	return nil
}
