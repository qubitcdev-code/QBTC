// Command qnr2-lab signs a fixed, disposable local execution schedule.
package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/internal/qledger"
)

const context = "QBTC/QNR2/lab"

var invalid = errors.New("invalid QNR2 lab frame")

type frame struct {
	Keys     [][]byte `json:"keys"`
	Manifest []byte   `json:"manifest"`
	History  []entry  `json:"history"`
}
type entry struct {
	Root       string   `json:"root"`
	Signatures [][]byte `json:"signatures"`
}
type reply struct {
	Root      string         `json:"root"`
	Signature []byte         `json:"signature,omitempty"`
	Report    map[string]any `json:"report"`
}

func describe(db *qledger.Store) (reply, error) {
	s, root := db.Tip()
	c, t := s.Counters(), s.Totals()
	left, err := c.Outstanding(t)
	if err != nil {
		return reply{}, err
	}
	return reply{Root: hex.EncodeToString(root[:]), Report: map[string]any{
		"height": s.Height(), "live": s.Live(), "gross": t.Gross, "burned": t.Burned, "unclaimed": left,
		"subsidies": t.Rewards, "fees": c.Fees, "redeemed": c.Redeemed,
	}}, nil
}

func message(s qledger.State, b qledger.Block, root utxo.Hash) []byte {
	h := sha256.New()
	h.Write([]byte(context + "\x00"))
	net := s.NetworkID()
	h.Write(net[:])
	h.Write(binary.LittleEndian.AppendUint64(nil, uint64(b.Height)))
	h.Write(b.Hash[:])
	h.Write(root[:])
	return h.Sum(nil)
}
func absent(i int, h int64) bool { return i == 3 && h >= 3 && h <= 5 }

func (f frame) verify(db *qledger.Store) ([]qledger.Block, []utxo.Hash, error) {
	_, genesis := db.Tip()
	roots := []utxo.Hash{genesis}
	var blocks []qledger.Block
	for _, e := range f.History {
		if len(e.Signatures) != 4 {
			return nil, nil, invalid
		}
		b, err := block(f.Keys, db)
		if err != nil {
			return nil, nil, err
		}
		root, err := db.Apply(b)
		if err != nil || e.Root != hex.EncodeToString(root[:]) {
			return nil, nil, invalid
		}
		s, _ := db.Tip()
		msg := message(s, b, root)
		for i, key := range f.Keys {
			sig := e.Signatures[i]
			if absent(i, b.Height) {
				if len(sig) != 0 {
					return nil, nil, invalid
				}
				continue
			}
			var pk mldsa65.PublicKey
			packed := [mldsa65.PublicKeySize]byte(key)
			pk.Unpack(&packed)
			if len(sig) != mldsa65.SignatureSize || !mldsa65.Verify(&pk, msg, []byte(context), sig) {
				return nil, nil, invalid
			}
		}
		blocks = append(blocks, b)
		roots = append(roots, root)
	}
	return blocks, roots, db.Audit()
}

func generate(home string) ([]byte, error) {
	var seed [mldsa65.SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(home, "seed"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if _, err = file.Write(seed[:]); err != nil {
		file.Close()
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	pub, _ := mldsa65.NewKeyFromSeed(&seed)
	return pub.Bytes(), nil
}

func run(home, mode string, data []byte) (any, error) {
	if mode == "gen" {
		return generate(home)
	}
	var f frame
	if mode == "init" {
		if json.Unmarshal(data, &f.Keys) != nil {
			return nil, invalid
		}
		m, err := manifest(f.Keys)
		return frame{f.Keys, m, []entry{}}, err
	}
	if mode != "step" && mode != "observe" && mode != "verify" {
		return nil, invalid
	}
	if json.Unmarshal(data, &f) != nil || len(f.History) > 8 || (mode == "verify" && len(f.History) != 8) || len(f.Keys) != 4 {
		return nil, invalid
	}
	for _, k := range f.Keys {
		if len(k) != mldsa65.PublicKeySize {
			return nil, invalid
		}
	}
	m, err := manifest(f.Keys)
	if err != nil || !bytes.Equal(m, f.Manifest) {
		return nil, invalid
	}
	dir, err := os.MkdirTemp("", "qnr2-verify-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	scratch, err := qledger.Open(filepath.Join(dir, "audit.db"), m)
	if err != nil {
		return nil, err
	}
	defer scratch.Close()
	blocks, roots, err := f.verify(scratch)
	if err != nil {
		return nil, err
	}
	if mode == "verify" {
		return describe(scratch)
	}
	var sk *mldsa65.PrivateKey
	if mode == "step" {
		if len(blocks) >= 8 {
			return nil, invalid
		}
		seed, err := os.ReadFile(filepath.Join(home, "seed"))
		if err != nil || len(seed) != mldsa65.SeedSize {
			return nil, invalid
		}
		packed := [mldsa65.SeedSize]byte(seed)
		var pub *mldsa65.PublicKey
		pub, sk = mldsa65.NewKeyFromSeed(&packed)
		eligible := false
		for i, k := range f.Keys {
			if bytes.Equal(k, pub.Bytes()) && !absent(i, int64(len(blocks)+1)) {
				eligible = true
			}
		}
		if !eligible {
			return nil, invalid
		}
	}
	db, err := qledger.Open(filepath.Join(home, "state.db"), m)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	s, root := db.Tip()
	h := s.Height()
	// A lost reply can leave a signer exactly one height ahead. Rebuild
	// that decision from authenticated history and require an exact store retry.
	retry := mode == "step" && h == int64(len(roots))
	if !retry && (h >= int64(len(roots)) || roots[h] != root) {
		return nil, invalid
	}
	for i := int(h); i < len(blocks); i++ {
		got, err := db.Apply(blocks[i])
		if err != nil || got != roots[i+1] {
			return nil, invalid
		}
	}
	if mode == "observe" {
		if err = db.Audit(); err != nil {
			return nil, err
		}
		return describe(db)
	}
	b, err := block(f.Keys, scratch)
	if err != nil {
		return nil, err
	}
	expected, err := scratch.Apply(b)
	if err != nil || (retry && expected != root) {
		return nil, invalid
	}
	root, err = db.Apply(b)
	if root != expected {
		return nil, invalid
	}
	if err != nil {
		return nil, err
	}
	if err = db.Audit(); err != nil {
		return nil, err
	}
	out, err := describe(db)
	if err != nil {
		return nil, err
	}
	out.Signature = make([]byte, mldsa65.SignatureSize)
	err = mldsa65.SignTo(sk, message(s, b, root), []byte(context), false, out.Signature)
	return out, err
}
func main() {
	if len(os.Args) != 2 {
		os.Exit(2)
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil || len(data) >= 1<<20 {
		os.Exit(2)
	}
	out, err := run("/data", os.Args[1], data)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err = json.NewEncoder(os.Stdout).Encode(out); err != nil {
		os.Exit(1)
	}
}
