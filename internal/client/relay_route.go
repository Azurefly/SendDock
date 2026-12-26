package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/gofrs/flock"

	"senddock/internal/proto"
)

type Probe struct {
	Relay            proto.Relay `json:"relay"`
	Version          string      `json:"version"`
	Kind             string      `json:"kind"`
	Fingerprint      string      `json:"fingerprint"`
	Latency          int64       `json:"latency"`
	PrivateLatency   int64       `json:"privateLatency,omitempty"`
	CertificateUntil int64       `json:"certificateUntil,omitempty"`
	SetupAvailable   bool        `json:"setupAvailable"`
	Pending          string      `json:"pending,omitempty"`
	proof            proto.RelayProbe
}

func (c *Client) probe(ctx context.Context, base string) (Probe, error) {
	var out Probe
	base, e := validateServer(base)
	if e != nil {
		return out, e
	}
	if strings.HasPrefix(c.Config.Server, "https:") && !strings.HasPrefix(base, "https:") {
		return out, errors.New("已启用 HTTPS，不能切换至明文服务")
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	nonce := proto.ID()
	at := time.Now()
	res, e := c.request(ctx, base, "GET", "/v1/move/probe/"+nonce, nil, nil, anonymous)
	if e != nil {
		return out, fmt.Errorf("连接检测未通过，检查地址、网络与 HTTPS 证书：%w", e)
	}
	defer res.Body.Close()
	var p proto.RelayProbe
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&p) != nil || !p.Valid(nonce) {
		return out, errors.New("未能验证 SendDock 服务器身份，请检查路径并确认服务版本至少为 0.3.0")
	}
	if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
		out.CertificateUntil = res.TLS.PeerCertificates[0].NotAfter.UnixMilli()
	}
	out.Latency = max(1, time.Since(at).Milliseconds())
	out.Version = p.Version
	out.Fingerprint = proto.NodePrint(p.Key)
	out.Kind = p.Kind
	out.Pending = p.Pending
	out.proof = p
	out.SetupAvailable = p.Setup != ""
	out.Relay = proto.Relay{Server: base, Key: p.Key}
	if !out.Relay.Valid() {
		return Probe{}, errors.New("服务器地址无效")
	}
	return out, nil
}

// Only a random nonce crosses the network when testing a candidate. Both
// addresses must identify the very same service, including the private URL.
func (c *Client) CheckRelay(ctx context.Context, addr, private string) (Probe, error) {
	p, e := c.probe(ctx, addr)
	if e != nil {
		return Probe{}, e
	}
	if strings.TrimSpace(private) != "" {
		q, e := c.probe(ctx, private)
		if e != nil {
			return Probe{}, fmt.Errorf("私网地址检测失败：%w", e)
		}
		if p.Relay.Key != q.Relay.Key {
			return Probe{}, errors.New("公网和私网地址指向不同服务器，已拒绝")
		}
		p.Relay.Private = q.Relay.Server
		p.PrivateLatency = q.Latency
	}
	if !p.Relay.Valid() {
		return Probe{}, errors.New("公网和私网地址需不同，且使用有效的 HTTPS 地址")
	}
	return p, nil
}
func (c *Client) relayJSON(ctx context.Context, base, method, path string, in, out any, mode credentials) error {
	var body []byte
	var e error
	if in != nil {
		body, e = json.Marshal(in)
		if e != nil {
			return e
		}
	}
	ttl := 25 * time.Second
	if strings.Contains(path, "/ready/") || strings.HasSuffix(path, "/activate") {
		ttl = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, ttl)
	defer cancel()
	res, e := c.request(ctx, base, method, path, body, map[string]string{"Content-Type": "application/json"}, mode)
	if e != nil {
		return e
	}
	if res.StatusCode != 200 {
		return responseError(res)
	}
	defer res.Body.Close()
	if out == nil {
		_, e = io.Copy(io.Discard, io.LimitReader(res.Body, 8192))
		return e
	}
	if json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(out) != nil {
		return errors.New("中转管理响应不完整")
	}
	return nil
}
func (c *Client) relayStatus(ctx context.Context, base string) (proto.RelayInfo, error) {
	var s proto.RelayInfo
	if e := c.relayJSON(ctx, base, "GET", "/v1/move/status", nil, &s, paired); e != nil {
		return s, e
	}
	if s.Root != c.Config.Root || s.Key == "" || s.Revision < 0 ||
		s.Current != nil && (!s.Current.Valid(c.Config.Root) || s.Current.Move.To.Key != s.Key) ||
		s.Forward != nil && (!s.Forward.Valid(c.Config.Root) || s.Forward.Move.From.Key != s.Key) {
		return s, errors.New("中转信息与管理员签名不符")
	}
	return s, nil
}

func (c *Client) privateRecord(name string, out any) error {
	b, e := os.ReadFile(filepath.Join(c.Dir, name+".age"))
	if e != nil {
		return e
	}
	if len(b) > 128<<10 {
		return errors.New("本地中转设置文件异常")
	}
	return c.unseal(b, out)
}
func (c *Client) sealRecord(name string, in any) error {
	recipient, e := age.ParseHybridRecipient(c.Config.Member.MetaKey)
	if e != nil {
		return e
	}
	b, e := seal(in, recipient)
	if e != nil {
		return e
	}
	return proto.Atomic(filepath.Join(c.Dir, name+".age"), b)
}
func (c *Client) routeFromDisk() (*proto.Transfer, error) {
	var t proto.Transfer
	e := c.privateRecord("relay-route", &t)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil || !t.Valid(c.Config.Root) || strings.HasPrefix(c.Config.Server, "https:") && !strings.HasPrefix(t.Move.To.Server, "https:") {
		return nil, errors.New("本机中转地址记录损坏或签名无效，请从可信备份恢复")
	}
	return &t, nil
}

// A separate CLI process can import a signed route while the desktop or
// agent is offline. Pick up atomic replacements on the next heartbeat/read.
func (c *Client) syncRoute() error {
	if c.Dir == "" || !c.routeMu.TryLock() {
		return nil
	}
	defer c.routeMu.Unlock()
	file, e := os.Stat(filepath.Join(c.Dir, "relay-route.age"))
	if os.IsNotExist(e) && c.route.Load() == nil {
		return nil
	}
	if e != nil {
		return errors.New("无法确认本机保存的中转地址，请检查配置目录")
	}
	if c.routeFile != nil && os.SameFile(c.routeFile, file) && c.routeFile.ModTime() == file.ModTime() && c.routeFile.Size() == file.Size() {
		return nil
	}
	next, e := c.routeFromDisk()
	if e != nil {
		return e
	}
	cur := c.route.Load()
	if next == nil || cur != nil && (next.Move.Revision < cur.Move.Revision || next.Move.Revision == cur.Move.Revision && *next != *cur) {
		return errors.New("本机保存的中转版本回退或发生冲突，已拒绝更新")
	}
	c.routeFile = file
	if cur == nil || *cur != *next {
		c.route.Store(next)
		c.preferPublicUntil.Store(0)
		c.checkedEndpoints.Clear()
		c.http.CloseIdleConnections()
		c.Wake()
		c.signal()
	}
	return nil
}

type nodeCheck struct {
	key   string
	until time.Time
}

// Recheck each signed URL independently, including a private route that
// comes back after a public fallback. A failed probe sends no device secrets.
func (c *Client) checkEndpoint(ctx context.Context, base, key string) error {
	if key == "" {
		return nil
	} // Original pairing, including pre-migration hubs.
	if v, ok := c.checkedEndpoints.Load(base); ok {
		check := v.(nodeCheck)
		if check.key == key && time.Now().Before(check.until) {
			return nil
		}
	}
	p, e := c.probe(ctx, base)
	if e != nil {
		return e
	}
	if p.Relay.Key != key || p.Kind == "empty" {
		return errors.New("中转身份与签名记录不一致，未发送本机凭据")
	}
	c.checkedEndpoints.Store(base, nodeCheck{key, time.Now().Add(time.Minute)})
	return nil
}
func (c *Client) restoreRoute() error {
	t, e := c.routeFromDisk()
	if e == nil {
		c.route.Store(t)
	}
	return e
}
func (c *Client) persistRoute(t proto.Transfer, used string) error {
	lock := flock.New(filepath.Join(c.Dir, "relay.lock"))
	if e := lock.Lock(); e != nil {
		return e
	}
	defer lock.Unlock()
	saved, e := c.routeFromDisk()
	if e != nil {
		return e
	}
	if saved != nil {
		if saved.Move.Revision > t.Move.Revision {
			c.route.Store(saved)
			c.Wake()
			c.signal()
			return errors.New("本机已有更新的地址，已拒绝旧迁移凭证")
		}
		if saved.Move.Revision == t.Move.Revision && *saved != t {
			return errors.New("同一中转版本出现不同指令，已停止更新")
		}
	}
	if saved == nil || *saved != t {
		if e = c.sealRecord("relay-route", t); e != nil {
			return e
		}
	}
	c.route.Store(&t)
	c.routeFile = nil
	c.preferPublicUntil.Store(0)
	if t.Move.To.Private != "" && used != t.Move.To.Private {
		c.preferPublicUntil.Store(proto.Now() + 60000)
	}
	c.checkedEndpoints.Clear()
	c.checkedEndpoints.Store(used, nodeCheck{t.Move.To.Key, time.Now().Add(time.Minute)})
	c.http.CloseIdleConnections()
	c.Wake()
	c.signal()
	return nil
}
func (c *Client) Ticket() string {
	if t := c.route.Load(); t != nil {
		return t.Ticket()
	}
	return ""
}
func (c *Client) ApplyTicket(ctx context.Context, code string) error {
	t, e := proto.ParseTicket(code, c.Config.Root)
	if e != nil {
		return e
	}
	return c.follow(ctx, t)
}
func (c *Client) follow(ctx context.Context, t proto.Transfer) error {
	c.routeMu.Lock()
	defer c.routeMu.Unlock()
	for hops := 0; hops < 8; hops++ {
		if !t.Valid(c.Config.Root) {
			return errors.New("无法验证管理员授权或原中转的切换确认")
		}
		if cur := c.route.Load(); cur != nil {
			if *cur == t {
				return nil
			}
			if cur.Move.Revision >= t.Move.Revision {
				return errors.New("已拒绝较早或冲突的迁移指令")
			}
		}
		dest := t.Move.To
		// Authenticate the new node before any bearer is transmitted.
		base := dest.Server
		var p Probe
		var e error
		if dest.Private != "" {
			p, e = c.probe(ctx, dest.Private)
			if e == nil && p.Relay.Key == dest.Key && p.Kind != "empty" {
				base = dest.Private
			}
		}
		if base == dest.Server {
			p, e = c.probe(ctx, base)
		}
		if e != nil {
			return fmt.Errorf("新中转暂时不可用，保留原地址并等待重试：%w", e)
		}
		if p.Relay.Key != dest.Key || p.Kind == "empty" {
			return errors.New("新服务器身份与迁移授权不一致，未发送本机凭据")
		}
		if p.Kind == "receiving" {
			if e = c.relayJSON(ctx, base, "POST", "/v1/move/activate", t, nil, anonymous); e != nil {
				return e
			}
		}
		info, e := c.relayStatus(ctx, base)
		if e != nil {
			return e
		}
		if info.Key != dest.Key || info.Revision < t.Move.Revision || info.Directory < t.Move.Directory {
			return errors.New("目标中心尚未完成迁移或身份不一致")
		}
		if next := info.Forward; next != nil {
			if next.Move.Revision <= t.Move.Revision {
				return errors.New("迁移链不连续")
			}
			t = *next
			continue
		}
		if info.Current == nil {
			return errors.New("目标服务器没有对应的切换记录")
		}
		if *info.Current != t {
			if info.Current.Move.Revision <= t.Move.Revision {
				return errors.New("目标服务器发布的地址与本机授权冲突")
			}
			t = *info.Current
			continue
		}
		var directory proto.Directory
		if e = c.relayJSON(ctx, base, "GET", "/v1/directory", nil, &directory, paired); e != nil {
			return e
		}
		if directory.Version < t.Move.Directory {
			return errors.New("目标设备名单落后于迁移时的版本")
		}
		if e = c.acceptDirectory(directory, true); e != nil {
			return e
		}
		if e := c.persistRoute(t, base); e != nil {
			return e
		}
		// CLI-only devices might not have a running agent. Only acknowledge
		// after the signed route reached disk. Heartbeats retry lost acks.
		ack, stop := context.WithTimeout(ctx, 3*time.Second)
		_ = c.relayJSON(ack, base, "POST", "/v1/move/ack", map[string]int64{"revision": t.Move.Revision}, nil, paired)
		stop()
		return nil
	}
	return errors.New("地址已多次变更，请从管理员导入最新迁移凭证")
}

type Candidate struct {
	Name        string      `json:"name"`
	Relay       proto.Relay `json:"relay"`
	Fingerprint string      `json:"fingerprint"`
	Checked     int64       `json:"checked"`
}

func (c *Client) candidates() ([]Candidate, error) {
	list := []Candidate{}
	e := c.privateRecord("relay-list", &list)
	if os.IsNotExist(e) {
		return list, nil
	}
	if e != nil || len(list) > 16 {
		return nil, errors.New("本机候选服务器列表不可用")
	}
	for _, x := range list {
		if !x.Relay.Valid() || x.Fingerprint != proto.NodePrint(x.Relay.Key) {
			return nil, errors.New("候选服务器身份无效")
		}
	}
	return list, nil
}
func (c *Client) Candidates() ([]Candidate, error) {
	c.candidateMu.Lock()
	defer c.candidateMu.Unlock()
	return c.candidates()
}
func (c *Client) SaveCandidate(name string, p Probe, remove bool) error {
	if !c.Config.Member.Owner {
		return errors.New("仅管理员可以管理候选地址")
	}
	c.candidateMu.Lock()
	defer c.candidateMu.Unlock()
	list, e := c.candidates()
	if e != nil {
		return e
	}
	out := []Candidate{}
	for _, item := range list {
		if item.Relay == p.Relay {
			continue
		}
		if item.Relay.Server == p.Relay.Server && !remove {
			return errors.New("该地址已保存但身份或私网入口不同，请先核对再移除旧记录")
		}
		out = append(out, item)
	}
	if !remove {
		name = strings.TrimSpace(name)
		if !proto.ValidName(name, 64) || len(out) >= 16 || !p.Relay.Valid() || p.Fingerprint != proto.NodePrint(p.Relay.Key) {
			return errors.New("请填写有效的服务器名称，最多保存 16 个地址")
		}
		out = append(out, Candidate{name, p.Relay, p.Fingerprint, proto.Now()})
	}
	return c.sealRecord("relay-list", out)
}
