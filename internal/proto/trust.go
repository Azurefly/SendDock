package proto

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"filippo.io/age"
	"strings"
)

const OpaqueName = "encrypted.sdc"
const MaxMembers = 32

type Identity struct {
	ID        string `json:"id"`
	PublicKey string `json:"key"`
	MetaKey   string `json:"metadata"`
	Verify    string `json:"verify"`
	Owner     bool   `json:"owner"`
	Revoked   bool   `json:"revoked"`
}
type Label struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
}
type Directory struct {
	Version   int64      `json:"version"`
	Keys      []Identity `json:"keys"`
	Labels    []byte     `json:"labels"`
	Signature string     `json:"signature"`
}
type Offer struct {
	Ref       string   `json:"ref"`
	Authority Identity `json:"authority"`
	Proof     string   `json:"proof"`
}
type Enrollment struct {
	TokenHash string   `json:"tokenHash"`
	Ref       string   `json:"ref"`
	Member    Identity `json:"member"`
	Label     []byte   `json:"label"`
	Proof     string   `json:"proof"`
	Expires   int64    `json:"expires,omitempty"`
}
type Approval struct {
	ID string `json:"id"`
	Label
	Code    string `json:"fingerprint"`
	Expires int64  `json:"expires"`
}
type DirectoryUpdate struct {
	Directory Directory `json:"directory"`
	Target    string    `json:"target"`
	Action    string    `json:"action"`
}

func (i Identity) Alias() string { return "device-" + i.ID }
func (i Identity) Valid() bool {
	if !ValidID(i.ID) || len(i.PublicKey) > 4096 || len(i.MetaKey) > 4096 || i.MetaKey == i.PublicKey || len(decode(i.Verify)) != ed25519.PublicKeySize {
		return false
	}
	_, a := age.ParseHybridRecipient(i.PublicKey)
	_, b := age.ParseHybridRecipient(i.MetaKey)
	return a == nil && b == nil
}
func (i Identity) Fingerprint() string {
	h := Digest(string(message("device", i)))
	return strings.ToUpper(h[:4] + " " + h[4:8] + " " + h[8:12] + " " + h[12:16])
}
func (d Directory) Find(id string) (Identity, bool) {
	for _, v := range d.Keys {
		if v.ID == id {
			return v, true
		}
	}
	return Identity{}, false
}
func (d Directory) Root() Identity {
	if len(d.Keys) > 0 {
		return d.Keys[0]
	}
	return Identity{}
}

func encode(b []byte) string { return base64.RawStdEncoding.EncodeToString(b) }
func decode(s string) []byte {
	b, err := base64.RawStdEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil
	}
	return b
}
func SigningKey(private ed25519.PrivateKey) string {
	return encode(private.Public().(ed25519.PublicKey))
}
func message(scope string, value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return append([]byte("SendDock/v2/"+scope+"\x00"), data...)
}
func sign(key ed25519.PrivateKey, scope string, value any) string {
	return encode(ed25519.Sign(key, message(scope, value)))
}
func verify(key string, scope string, value any, sig string) bool {
	k := decode(key)
	return len(k) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(k), message(scope, value), decode(sig))
}
func (d *Directory) Sign(key ed25519.PrivateKey) {
	d.Signature = ""
	d.Signature = sign(key, "directory", *d)
}
func (d Directory) Validate(root string) error {
	sig := d.Signature
	d.Signature = ""
	if d.Version < 1 || len(d.Keys) < 1 || len(d.Keys) > 120 || len(d.Labels) < 128 || len(d.Labels) > 256<<10 ||
		d.Keys[0].Verify != root || !d.Keys[0].Owner || d.Keys[0].Revoked || !verify(root, "directory", d, sig) {
		return errors.New("无法验证管理员签名，已停止使用设备列表")
	}
	seen := map[string]bool{}
	count := 0
	for idx, k := range d.Keys {
		if k.Owner != (idx == 0) || !k.Valid() || seen[k.ID] || seen[k.PublicKey] || seen[k.MetaKey] || seen[k.Verify] {
			return errors.New("设备身份无效或重复")
		}
		seen[k.ID] = true
		seen[k.PublicKey] = true
		seen[k.MetaKey] = true
		seen[k.Verify] = true
		if !k.Revoked {
			count++
		}
	}
	if count > MaxMembers {
		return errors.New("已达配对设备数量上限")
	}
	return nil
}

// The random 26-character enrollment secret is transferred by the user.
// Only its reference and domain-separated authentication tags cross the relay.
func OfferRef(code string) string { return Digest("SendDock/v2/offer-id\x00" + code) }
func tag(secret, scope string, v any) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(message(scope, v))
	return hex.EncodeToString(m.Sum(nil))
}
func (o *Offer) Seal(code string) { o.Ref = OfferRef(code); o.Proof = tag(code, "offer", o.Authority) }
func (o Offer) Authentic(code string) bool {
	return o.Ref == OfferRef(code) && o.Authority.Owner && !o.Authority.Revoked && o.Authority.Valid() && hmac.Equal([]byte(o.Proof), []byte(tag(code, "offer", o.Authority)))
}
func (p *Enrollment) Seal(code string) {
	p.Ref = OfferRef(code)
	p.Proof = ""
	p.Expires = 0
	p.Proof = tag(code, "enrollment", *p)
}
func (p Enrollment) Authentic(code string) bool {
	proof := p.Proof
	p.Proof = ""
	p.Expires = 0
	return p.Ref == OfferRef(code) && !p.Member.Owner && !p.Member.Revoked && p.Member.Valid() && hmac.Equal([]byte(proof), []byte(tag(code, "enrollment", p)))
}

func (m Meta) Wire() Meta { m.Name = OpaqueName; return m }
func (m Meta) signed(from string) any {
	m.Signature = ""
	return struct {
		From string
		Meta Meta
	}{from, m.Wire()}
}
func (m *Meta) Sign(from string, key ed25519.PrivateKey) {
	m.Signature = sign(key, "file", m.signed(from))
}
func (m Meta) ValidSignature(s Identity) bool {
	return len(m.Sealed) > 0 && len(m.Sealed) <= 192<<10 && verify(s.Verify, "file", m.signed(s.ID), m.Signature)
}

type savedReceipt struct {
	ID, Sender, Recipient, Hash, Manifest string
	Bytes                                 int64
}

func (j Job) saved(who string) savedReceipt {
	return savedReceipt{j.ID, j.From, who, j.Hash, j.Signature, j.Bytes}
}
func (j Job) SignReceipt(id string, key ed25519.PrivateKey) string {
	return sign(key, "receipt", j.saved(id))
}
func (j Job) CheckReceipt(who Identity, proof string) bool {
	return verify(who.Verify, "receipt", j.saved(who.ID), proof)
}

// Short-lived proof of possession, independent of the database's bearer digest.
type RequestProof struct {
	ID, Method, Path, Body, Range, Offset, Nonce string
	Time                                         int64
}

func (p RequestProof) Sign(key ed25519.PrivateKey) string { return sign(key, "request", p) }
func (p RequestProof) VerifyWith(pub, sig string) bool    { return verify(pub, "request", p, sig) }
