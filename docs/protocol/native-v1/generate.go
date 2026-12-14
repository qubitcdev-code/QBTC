// Command native-v1 builds public, synthetic QNR1 review fixtures.
// No private material is read or exported. Never use these seeds for funds.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	abci "github.com/cometbft/cometbft/abci/types"
	ml "github.com/cometbft/cometbft/crypto/mldsa65"
	cmt "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
)

type id [32]byte

func (v id) MarshalText() ([]byte, error) { return []byte(hex.EncodeToString(v[:])), nil }
func hash(tag string, parts ...[]byte) id {
	h := sha256.New()
	h.Write([]byte("QBTC/QNR1/" + tag + "\x00"))
	for _, p := range parts {
		h.Write(p)
	}
	return id(h.Sum(nil))
}
func u32(n uint32) []byte { return binary.LittleEndian.AppendUint32(nil, n) }
func u64(n uint64) []byte { return binary.LittleEndian.AppendUint64(nil, n) }

// The fixture uses less than 2^64 atoms even after rewards.
func amount(n uint64) []byte      { return append(u64(n), u64(0)...) }
func join(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
func check(err error) {
	if err != nil {
		panic(err)
	}
}

type account struct {
	owner id
	pub   [mldsa65.PublicKeySize]byte
	sk    *mldsa65.PrivateKey
}

func key(first byte) account {
	pk, sk := mldsa65.NewKeyFromSeed(&[mldsa65.SeedSize]byte{first})
	a := account{sk: sk}
	pk.Pack(&a.pub)
	a.owner = sha256.Sum256(join([]byte("QBTC/OWNER/v1\x00"), a.pub[:]))
	return a
}

const epoch = 951782400 // 2000-02-29T00:00:00Z
const share = 475334331155161

type fixture struct {
	manifest   []byte
	network    id
	owners     [4]account
	validators *types.ValidatorSet
}

func genesis() fixture {
	var f fixture
	var validators []*types.Validator
	for i := range 4 {
		v := key(byte(i + 11))
		pk, err := ml.NewPubKeyFromBytes(v.pub[:])
		check(err)
		validators = append(validators, types.NewValidator(pk, 1))
		f.owners[i] = key(byte(i + 1))
	}
	f.validators = types.NewValidatorSet(validators)
	nonce := sha256.Sum256([]byte("QNR1 public example"))
	b := join([]byte("QNR1"), nonce[:], u64(epoch))
	for i, v := range f.validators.Validators {
		b = join(b, v.PubKey.Bytes(), u64(1), f.owners[i].owner[:])
	}
	f.manifest = join(b, u32(2), []byte{0}, amount(100), f.owners[0].owner[:], u64(1), []byte{2}, amount(1), f.owners[1].owner[:], u64(4))
	f.network = hash("network", f.manifest)
	return f
}

type coin struct {
	Value uint64 `json:"value,string"`
	Owner id     `json:"owner"`
	First uint64 `json:"first_height"`
}

func (c coin) encode() []byte { return join(amount(c.Value), []byte{1}, c.Owner[:], u64(c.First)) }

type spend struct {
	ID     id     `json:"id"`
	Digest id     `json:"digest"`
	Raw    string `json:"raw"`
}

func sign(n, prev id, c coin, signer account, out coin, context string) spend {
	body := join([]byte("QNR1"), []byte{2, 0}, n[:], []byte{1, 0}, prev[:], u32(0), []byte{1, 0}, amount(out.Value), []byte{1}, out.Owner[:])
	d := hash("spend", body, u32(0), c.encode())
	sig := make([]byte, mldsa65.SignatureSize)
	check(mldsa65.SignTo(signer.sk, d[:], []byte(context), false, sig))
	return spend{hash("tx", body), d, hex.EncodeToString(join(body, signer.pub[:], sig))}
}

// All fixture transactions have one output, so every index is zero.
type snapshot struct {
	Height  uint64      `json:"height"`
	Block   id          `json:"block"`
	Seconds uint64      `json:"seconds"`
	Nanos   uint32      `json:"nanos"`
	Burned  uint64      `json:"burned,string"`
	Paid    [4]uint64   `json:"paid"`
	Created []id        `json:"created"`
	Unspent map[id]coin `json:"unspent"`
	App     id          `json:"app_hash"`
	Request string      `json:"request_sha256,omitempty"`
	Results string      `json:"results_hash,omitempty"`
}

func less(a, b id) int { return bytes.Compare(a[:], b[:]) }
func (s *snapshot) seal(n id) {
	b := join(n[:], u64(s.Height), s.Block[:], u64(s.Seconds), u32(s.Nanos))
	var total uint64
	for _, p := range s.Paid {
		total += p
	}
	for _, v := range []uint64{100, 0, 1 + total, 0, 0, 0, 101 + total, s.Burned} {
		b = append(b, amount(v)...)
	}
	for _, v := range s.Paid {
		b = append(b, amount(v)...)
	}
	slices.SortFunc(s.Created, less)
	b = append(b, u64(uint64(len(s.Created)))...)
	for _, v := range s.Created {
		b = append(b, v[:]...)
	}
	b = append(b, u64(uint64(len(s.Unspent)))...)
	for _, v := range s.Created {
		if c, ok := s.Unspent[v]; ok {
			b = append(b, join(v[:], u32(0), c.encode())...)
		}
	}
	s.App = hash("state", b)
}
func (f fixture) request(s snapshot, txs ...spend) *abci.RequestFinalizeBlock {
	r := &abci.RequestFinalizeBlock{Height: int64(s.Height), Hash: s.Block[:], Time: time.Unix(int64(s.Seconds), int64(s.Nanos)).UTC(), NextValidatorsHash: f.validators.Hash(), ProposerAddress: f.validators.Validators[0].Address}
	for _, tx := range txs {
		raw, err := hex.DecodeString(tx.Raw)
		check(err)
		r.Txs = append(r.Txs, raw)
	}
	if s.Height > 1 {
		for i, v := range f.validators.Validators {
			flag := cmt.BlockIDFlagCommit
			if s.Height == 2 && i == 3 {
				flag = cmt.BlockIDFlagAbsent
			}
			r.DecidedLastCommit.Votes = append(r.DecidedLastCommit.Votes, abci.VoteInfo{Validator: abci.Validator{Address: v.Address, Power: v.VotingPower}, BlockIdFlag: flag})
		}
	}
	return r
}
func fingerprint(r *abci.RequestFinalizeBlock) string {
	b, err := r.Marshal()
	check(err)
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

type vectors struct {
	Manifest    string     `json:"manifest"`
	Network     id         `json:"network"`
	Chain       string     `json:"chain"`
	Transfer    spend      `json:"transfer"`
	RewardSpend spend      `json:"reward_spend"`
	WrongDomain spend      `json:"wrong_domain"`
	Conflict    string     `json:"conflicting_h2_request_sha256"`
	States      []snapshot `json:"states"`
}

func example() vectors {
	f := genesis()
	n := f.network
	o := f.owners
	a, b := hash("grant", n[:], u32(0)), hash("grant", n[:], u32(1))
	g := coin{100, o[0].owner, 1}
	locked := coin{1, o[1].owner, 4}
	out := coin{98, o[1].owner, 1}
	v := vectors{Manifest: hex.EncodeToString(f.manifest), Network: n, Chain: "qnr1-" + base64.RawURLEncoding.EncodeToString(n[:])}
	v.Transfer = sign(n, a, g, o[0], out, "QBTC/QNR1")
	v.WrongDomain = sign(n, a, g, o[0], out, "QBTC/TX/v2")
	s := snapshot{Seconds: epoch, Created: []id{a, b}, Unspent: map[id]coin{a: g, b: locked}}
	save := func(txs ...spend) {
		if s.Height > 0 {
			s.Block = hash("fixture", u64(s.Height))
			s.Request = fingerprint(f.request(s, txs...))
			results := []*abci.ExecTxResult{}
			for range txs {
				results = append(results, &abci.ExecTxResult{})
			}
			s.Results = hex.EncodeToString(state.TxResultsHash(results))
		}
		s.seal(n)
		v.States = append(v.States, s)
		s.Created = slices.Clone(s.Created)
		clone := make(map[id]coin)
		for k, c := range s.Unspent {
			clone[k] = c
		}
		s.Unspent = clone
	}
	save()
	s.Height = 1
	delete(s.Unspent, a)
	s.Created = append(s.Created, v.Transfer.ID)
	s.Unspent[v.Transfer.ID] = out
	s.Burned = 2
	save(v.Transfer)
	s.Height = 2
	s.Seconds++
	for i := range 3 {
		point := hash("reward", n[:], u64(2), []byte{byte(i)})
		s.Created = append(s.Created, point)
		s.Paid[i] = share
		s.Unspent[point] = coin{share, o[i].owner, 3}
	}
	save()
	conflict := f.request(s)
	conflict.Time = conflict.Time.Add(time.Nanosecond)
	v.Conflict = fingerprint(conflict)
	s.Height = 3
	s.Nanos = 1
	reward := hash("reward", n[:], u64(2), []byte{0})
	payment := coin{share - 1, o[2].owner, 3}
	v.RewardSpend = sign(n, reward, s.Unspent[reward], o[0], payment, "QBTC/QNR1")
	delete(s.Unspent, reward)
	s.Unspent[v.RewardSpend.ID] = payment
	s.Created = append(s.Created, v.RewardSpend.ID)
	s.Burned++
	save(v.RewardSpend)
	return v
}
func generate() []byte {
	raw, err := json.MarshalIndent(example(), "", "  ")
	check(err)
	return append(raw, '\n')
}
func main() { _, err := os.Stdout.Write(generate()); check(err) }
