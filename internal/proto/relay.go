package proto

import (
	"crypto/ed25519"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

// Relay keys are independent of device keys. They attest to a running
// installation and never grant decryption or device administration rights.
const (
	RelayProtocol = 1
	MoveChunk     = 1 << 20
	MaxManifest   = 24 << 20
	MoveLease     = 15 * 60 * 1000
)

type Relay struct {
	Server  string `json:"server"`
	Private string `json:"private,omitempty"`
	Key     string `json:"key"`
}

var servicePath = regexp.MustCompile("^(?:/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*)*$")

func ServiceURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, e := url.Parse(raw)
	if e != nil || u.Scheme == "" || len(raw) > 512 || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !servicePath.MatchString(u.Path) || u.EscapedPath() != u.Path || u.Opaque != "" || strings.ContainsAny(raw, "?#%\\") || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("请填写完整的 HTTPS 地址，不要包含用户信息、参数或转义字符")
	}
	// Normalize the scheme before any HTTPS-only check. Keep the displayed
	// host ASCII so a signed address cannot hide directional control marks.
	for _, r := range u.Host {
		if r < 33 || r > 126 {
			return "", errors.New("请使用 ASCII 域名或国际化域名的 Punycode 格式")
		}
	}
	raw = u.Scheme + raw[strings.IndexByte(raw, ':'):]
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (ip.IsLoopback() || u.Hostname() == "localhost")) {
		return "", errors.New("非本机服务必须使用 HTTPS")
	}
	if u.Port() != "" {
		n, err := net.LookupPort("tcp", u.Port())
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("服务端口无效")
		}
	}
	return raw, nil
}
func (r Relay) Valid() bool {
	s, e := ServiceURL(r.Server)
	if e != nil || s != r.Server || len(decode(r.Key)) != ed25519.PublicKeySize {
		return false
	}
	if r.Private != "" {
		p, e := ServiceURL(r.Private)
		if e != nil || p != r.Private || p == s || strings.HasPrefix(s, "https:") && !strings.HasPrefix(p, "https:") {
			return false
		}
	}
	return true
}
func NodePrint(key string) string {
	b := strings.ToUpper(Digest(key))
	return b[:6] + " " + b[6:12] + " " + b[12:18] + " " + b[18:24]
}

type RelayProbe struct {
	Protocol  int    `json:"protocol"`
	Version   string `json:"version"`
	Key       string `json:"key"`
	Nonce     string `json:"nonce"`
	Kind      string `json:"kind"`
	Pending   string `json:"pending,omitempty"`
	Setup     string `json:"setup,omitempty"`
	Signature string `json:"signature"`
}

func (p *RelayProbe) Seal(key ed25519.PrivateKey, inviteHash string) {
	p.Key = SigningKey(key)
	p.Setup = ""
	p.Signature = ""
	if ValidHash(inviteHash) {
		p.Setup = tag(inviteHash, "relay-offer", *p)
	}
	p.Signature = sign(key, "relay-probe", *p)
}
func (p RelayProbe) Valid(nonce string) bool {
	s := p.Signature
	p.Signature = ""
	return p.Protocol == RelayProtocol && (p.Kind == "receiving" && ValidID(p.Pending) || p.Pending == "" && (p.Kind == "empty" || p.Kind == "active" || p.Kind == "frozen" || p.Kind == "retired")) && ValidID(nonce) && p.Nonce == nonce && verify(p.Key, "relay-probe", p, s)
}
func (p RelayProbe) Accepts(code string) bool {
	s := p.Setup
	p.Setup = ""
	p.Signature = ""
	return len(code) == 20 && hmac.Equal([]byte(s), []byte(tag(Digest(code), "relay-offer", p)))
}

// A version only increases, including when returning to a previous address.
// Authorization binds both TLS endpoints, both node keys and the exact snapshot.
type Move struct {
	ID        string `json:"id"`
	Revision  int64  `json:"revision"`
	Owner     string `json:"owner"`
	Root      string `json:"root"`
	From      Relay  `json:"from"`
	To        Relay  `json:"to"`
	Issued    int64  `json:"issued"`
	Directory int64  `json:"directory"`
	Manifest  string `json:"manifest,omitempty"`
	Length    int64  `json:"length,omitempty"`
	Bytes     int64  `json:"bytes,omitempty"`
	Signature string `json:"signature"`
}

func (m Move) Alias() bool { return m.From.Key == m.To.Key }
func (m *Move) Sign(k ed25519.PrivateKey) {
	m.Signature = ""
	m.Signature = sign(k, "relay-move", *m)
}
func (m Move) Basic() bool {
	return ValidID(m.ID) && m.Revision > 0 && m.Issued > 0 && m.Directory > 0 && ValidID(m.Owner) && m.From.Valid() && m.To.Valid() && m.From != m.To &&
		!(strings.HasPrefix(m.From.Server, "https:") && !strings.HasPrefix(m.To.Server, "https:"))
}
func (m Move) Valid(root string) bool {
	if m.Root != root || !m.Basic() {
		return false
	}
	if m.Alias() {
		if m.Manifest != "" || m.Length != 0 || m.Bytes != 0 {
			return false
		}
	} else if !ValidHash(m.Manifest) || m.Length < 1 || m.Length > MaxManifest || m.Bytes < 0 || m.Bytes > 1<<60 {
		return false
	}
	s := m.Signature
	m.Signature = ""
	return verify(root, "relay-move", m, s)
}

type Claim struct {
	Move Move   `json:"move"`
	Tag  string `json:"tag"`
}

func (m Move) Claim(hash string) Claim { return Claim{Move: m, Tag: tag(hash, "relay-claim", m)} }
func (c Claim) ValidCode(hash string) bool {
	return ValidHash(hash) && hmac.Equal([]byte(c.Tag), []byte(c.Move.Claim(hash).Tag))
}

type Transfer struct {
	Move  Move   `json:"move"`
	Proof string `json:"proof"`
}

func (m Move) Ready(key ed25519.PrivateKey) Transfer {
	return Transfer{m, sign(key, "relay-ready", m)}
}
func (v Transfer) Prepared() bool { return verify(v.Move.To.Key, "relay-ready", v.Move, v.Proof) }
func (m Move) Commit(key ed25519.PrivateKey) Transfer {
	return Transfer{m, sign(key, "relay-commit", m)}
}
func (v Transfer) Valid(root string) bool {
	return v.Move.Valid(root) && verify(v.Move.From.Key, "relay-commit", v.Move, v.Proof)
}
func (v Transfer) Ticket() string {
	b, _ := json.Marshal(v)
	return "SD1-" + encode(b)
}
func ParseTicket(code, root string) (Transfer, error) {
	var t Transfer
	code = strings.Join(strings.Fields(code), "")
	if !strings.HasPrefix(code, "SD1-") || len(code) > 12000 || json.Unmarshal(decode(code[4:]), &t) != nil || !t.Valid(root) {
		return Transfer{}, errors.New("迁移凭证无效，请从原管理员设备重新复制")
	}
	return t, nil
}

type MoveCancel struct {
	ID    string `json:"id"`
	From  string `json:"from"`
	Proof string `json:"proof"`
}

func CancelMove(key ed25519.PrivateKey, id string) MoveCancel {
	return MoveCancel{id, SigningKey(key), sign(key, "relay-abort", id)}
}
func (v MoveCancel) Valid(m Move) bool {
	return v.ID == m.ID && v.From == m.From.Key && verify(v.From, "relay-abort", v.ID, v.Proof)
}

// This is the authenticated, device-only view. No token digests or setup codes.
type RelayInfo struct {
	Key       string    `json:"key"`
	Root      string    `json:"root"`
	Revision  int64     `json:"revision"`
	Current   *Transfer `json:"current,omitempty"`
	Forward   *Transfer `json:"forward,omitempty"`
	Frozen    *Move     `json:"frozen,omitempty"`
	Expires   int64     `json:"expires,omitempty"`
	Quota     int64     `json:"quota"`
	Free      int64     `json:"free"`
	Reserve   int64     `json:"reserve"`
	Used      int64     `json:"used"`
	Jobs      int       `json:"jobs"`
	Active    int       `json:"active"`
	Devices   int       `json:"devices"`
	Updated   int       `json:"updated"`
	Awaiting  []string  `json:"awaiting,omitempty"`
	Version   string    `json:"version"`
	Directory int64     `json:"directory"`
}
type Manifest struct {
	Directory Directory         `json:"directory"`
	Tokens    map[string]string `json:"tokens"`
	Jobs      []Job             `json:"jobs"`
	Prefix    map[string]string `json:"prefix"`
}

func (s Manifest) Size() int64 {
	var total int64
	for _, j := range s.Jobs {
		if j.Active() {
			total += j.Offset
		}
	}
	return total
}

// Check all authenticated records again at the destination before committing
// any live rows. Names remain sealed. Locally meaningful fields are rebuilt.
func (s Manifest) Validate(m Move) error {
	if s.Directory.Validate(m.Root) != nil || s.Directory.Root().ID != m.Owner || s.Directory.Version != m.Directory ||
		len(s.Tokens) != len(s.Directory.Keys) {
		return errors.New("迁移设备名单与管理员授权不符")
	}
	keys := map[string]Identity{}
	tokens := map[string]bool{}
	for _, k := range s.Directory.Keys {
		t := s.Tokens[k.ID]
		if !ValidHash(t) || tokens[t] {
			return errors.New("迁移的设备凭据摘要不完整或重复")
		}
		keys[k.ID] = k
		tokens[t] = true
	}
	jobs := map[string]bool{}
	var total int64
	for _, j := range s.Jobs {
		if jobs[j.ID] || Validate(j.Meta) != nil || j.Name != OpaqueName || !j.Meta.ValidSignature(keys[j.From]) ||
			j.From != keys[j.From].ID || j.Created <= 0 || j.Updated <= 0 || j.Expires <= 0 || j.Offset < 0 || j.Offset > j.Bytes || len(j.To) != len(j.Deliveries) {
			return errors.New("迁移任务的身份、清单或签名无效")
		}
		jobs[j.ID] = true
		switch j.Stage {
		case Uploading:
			if j.Offset > 0 && !ValidHash(s.Prefix[j.ID]) {
				return errors.New("缺少未传完文件的分块校验值")
			}
		case Stored:
			if j.Offset != j.Bytes || j.StoredAt <= 0 {
				return errors.New("暂存文件不完整")
			}
		case Expired, Canceled, Completed:
		default:
			return errors.New("未知的迁移任务状态")
		}
		recipients := map[string]bool{}
		for i, id := range j.To {
			d := j.Deliveries[i]
			receiver, exists := keys[id]
			if !exists || recipients[id] || id == j.From || id != d.Device || d.Offset < 0 || d.Offset > j.Bytes {
				return errors.New("迁移任务收件人或进度无效")
			}
			recipients[id] = true
			switch d.State {
			case Saved:
				if d.Offset != j.Bytes || !j.CheckReceipt(receiver, d.Proof) {
					return errors.New("收件回执签名无效")
				}
			case Waiting, Receiving, Failed, Canceled, Expired:
				if j.Stage == Completed {
					return errors.New("已送达的任务缺少签收证明")
				}
			default:
				return fmt.Errorf("未知的投递状态")
			}
		}
		if j.Active() {
			if j.Offset > 1<<60-total {
				return errors.New("迁移数据过大")
			}
			total += j.Offset
		}
	}
	if total != m.Bytes {
		return errors.New("迁移字节数不符")
	}
	return nil
}
