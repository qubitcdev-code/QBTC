// Command asset-v1 prints deterministic QAL1 examples for protocol review.
// All keys and amounts are synthetic. This fixture does not validate or submit transactions.
package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/gowebpki/jcs"
	utxo "github.com/qubitcdev-code/QBTC"
	"github.com/qubitcdev-code/QBTC/genesis"
)

type id [32]byte

func (v id) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(v[:])), nil }

func hash(tag string, data []byte) id {
	return sha256.Sum256(append([]byte("QBTC/LAB/"+tag+"/1\x00"), data...))
}

var le = binary.LittleEndian

// The fixed examples use only the low word of each unsigned 128-bit field.
func amount(dst []byte, n uint64) []byte {
	return le.AppendUint64(le.AppendUint64(dst, n), 0)
}

type point struct {
	TxID  id     `json:"tx_id"`
	Index uint32 `json:"index"`
}

func (p point) appendTo(dst []byte) []byte {
	return le.AppendUint32(append(dst, p.TxID[:]...), p.Index)
}

type output struct {
	point
	Asset id     `json:"asset_id"`
	Owner id     `json:"owner_id"`
	Units uint64 `json:"amount,string"`
}

type signer struct {
	owner  id
	key    [mldsa65.PublicKeySize]byte
	secret *mldsa65.PrivateKey
}

func participant(first byte) signer {
	pub, secret := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{first})
	s := signer{secret: secret}
	pub.Pack(&s.key)
	s.owner = id(utxo.OwnerID(s.key))
	return s
}

type transaction struct {
	Operation    string `json:"operation"`
	Sender       id     `json:"sender_id"`
	Recipient    id     `json:"recipient_id"`
	Quantity     uint64 `json:"quantity,string"`
	Fee          uint64 `json:"fee,string"`
	NativeChange uint64 `json:"native_change,string"`
	Body         string `json:"body_hex"`
	TxID         id     `json:"tx_id"`
	Digest       id     `json:"signing_digest"`
	Signature    id     `json:"signature_sha256"`
	Transport    id     `json:"transport_hash"`
}

func example(network id, op byte, asset id, sender signer, recipient id, quantity, fee, change uint64, native point, tokens ...point) transaction {
	body := append([]byte("QAL1"), network[:]...)
	body = append(body, op)
	body = append(body, asset[:]...)
	body = append(body, recipient[:]...)
	body = amount(amount(amount(body, quantity), fee), change)
	body = native.appendTo(body)
	body = append(body, byte(len(tokens)))
	for _, p := range tokens {
		body = p.appendTo(body)
	}
	digest := hash("sign", body)
	signature := make([]byte, mldsa65.SignatureSize)
	context := []byte("QBTC/LAB/1")
	if err := mldsa65.SignTo(sender.secret, digest[:], context, false, signature); err != nil {
		panic(err)
	}
	var pub mldsa65.PublicKey
	pub.Unpack(&sender.key)
	if !mldsa65.Verify(&pub, digest[:], context, signature) {
		panic("fixture signature does not verify")
	}
	wire := append(append(slices.Clone(body), sender.key[:]...), signature...)
	return transaction{
		Operation: []string{"", "issue", "transfer"}[op], Sender: sender.owner, Recipient: recipient,
		Quantity: quantity, Fee: fee, NativeChange: change, Body: hex.EncodeToString(body),
		TxID: hash("tx", body), Digest: digest, Signature: sha256.Sum256(signature), Transport: sha256.Sum256(wire),
	}
}

type checkpoint struct {
	Height  uint64   `json:"height"`
	Burned  uint64   `json:"burned,string"`
	Supply  uint64   `json:"supply,string"`
	Outputs []output `json:"utxos"`
	Hash    id       `json:"state_hash"`
}

func state(network id, height, burned uint64, asset id, supply uint64, outputs ...output) checkpoint {
	slices.SortFunc(outputs, func(a, b output) int {
		if c := bytes.Compare(a.TxID[:], b.TxID[:]); c != 0 {
			return c
		}
		return cmp.Compare(a.Index, b.Index)
	})
	raw := amount(le.AppendUint64(slices.Clone(network[:]), height), burned)
	if supply == 0 {
		raw = le.AppendUint32(raw, 0)
	} else {
		raw = le.AppendUint32(raw, 1)
		raw = amount(append(raw, asset[:]...), supply)
	}
	raw = le.AppendUint32(raw, uint32(len(outputs)))
	var native, tokens uint64
	for _, out := range outputs {
		raw = out.appendTo(raw)
		raw = append(raw, out.Asset[:]...)
		raw = append(raw, out.Owner[:]...)
		raw = amount(raw, out.Units)
		switch out.Asset {
		case id{}:
			native += out.Units
		case asset:
			tokens += out.Units
		default:
			panic("unexpected fixture asset")
		}
	}
	if native+burned != 200 || tokens != supply {
		panic("fixture supply mismatch")
	}
	return checkpoint{height, burned, supply, outputs, hash("state", raw)}
}

func manifestExample(raw []byte) map[string]string {
	base, err := genesis.Parse(raw)
	if err != nil {
		panic(err)
	}
	wrapper, err := jcs.Transform(append(append([]byte(`{"base":`), base.CanonicalJSON()...), []byte(`,"experiment":"QAL1"}`)...))
	if err != nil {
		panic(err)
	}
	network := hash("network", wrapper)
	digest := sha256.Sum256(wrapper)
	return map[string]string{
		"wrapper_sha256": hex.EncodeToString(digest[:]),
		"network_id":     hex.EncodeToString(network[:]),
		"chain_id":       "qal1-" + base64.RawURLEncoding.EncodeToString(network[:]),
	}
}

func generate(raw []byte) []byte {
	network := id(bytes.Repeat([]byte{0x44}, 32))
	a, b := participant(1), participant(2)
	genesis := hash("genesis", network[:])
	native := id{}
	fundA := output{point{genesis, 0}, native, a.owner, 100}
	fundB := output{point{genesis, 1}, native, b.owner, 100}
	issue := example(network, 1, native, a, a.owner, 1000, 10, 90, fundA.point)
	body, err := hex.DecodeString(issue.Body)
	if err != nil {
		panic(err)
	}
	asset := hash("asset", body)
	changeA := output{point{issue.TxID, 0}, native, a.owner, 90}
	issued := output{point{issue.TxID, 1}, asset, a.owner, 1000}
	send := example(network, 2, asset, a, b.owner, 250, 2, 88, changeA.point, issued.point)
	nativeA := output{point{send.TxID, 0}, native, a.owner, 88}
	receivedB := output{point{send.TxID, 1}, asset, b.owner, 250}
	tokensA := output{point{send.TxID, 2}, asset, a.owner, 750}
	back := example(network, 2, asset, b, a.owner, 1, 1, 99, fundB.point, receivedB.point)
	nativeB := output{point{back.TxID, 0}, native, b.owner, 99}
	receivedA := output{point{back.TxID, 1}, asset, a.owner, 1}
	tokensB := output{point{back.TxID, 2}, asset, b.owner, 249}
	states := []checkpoint{
		state(network, 0, 0, native, 0, fundA, fundB),
		state(network, 1, 10, asset, 1000, changeA, issued, fundB),
		state(network, 2, 12, asset, 1000, nativeA, receivedB, tokensA, fundB),
		state(network, 3, 13, asset, 1000, nativeA, tokensA, nativeB, receivedA, tokensB),
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{
		"manifest_example": manifestExample(raw),
		"network_id":       network, "owners": map[string]id{"A": a.owner, "B": b.owner},
		"genesis_tx_id": genesis, "asset_id": asset,
		"transactions": []transaction{issue, send, back}, "states": states,
	}); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func main() {
	raw, err := os.ReadFile("genesis/testdata/devnet-v2.json")
	if err != nil {
		panic(err)
	}
	if _, err := os.Stdout.Write(generate(raw)); err != nil {
		panic(err)
	}
}
