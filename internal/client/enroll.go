package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/gofrs/flock"
	"senddock/internal/proto"
	"senddock/internal/vault"
)

func seal(data any, recipients ...age.Recipient) ([]byte, error) {
	var buf bytes.Buffer
	w, e := age.Encrypt(&buf, recipients...)
	if e != nil {
		return nil, e
	}
	if e = json.NewEncoder(w).Encode(data); e != nil {
		return nil, e
	}
	if e = w.Close(); e != nil {
		return nil, e
	}
	return buf.Bytes(), nil
}
func (c *Client) unseal(data []byte, out any) error {
	r, e := age.Decrypt(bytes.NewReader(data), c.metadata)
	if e == nil {
		b, err := io.ReadAll(io.LimitReader(r, 65537))
		if err == nil && len(b) <= 65536 && json.Unmarshal(b, out) == nil {
			return nil
		}
	}
	return errors.New("本机无法验证加密元数据")
}

func LoadWith(dir, pass string) (*Client, error) {
	b, e := vault.Open(dir, pass, "解锁 SendDock 的设备身份，查看传输进度", false)
	if e != nil {
		return nil, e
	}
	defer clear(b)
	return loadProfile(dir, b)
}

// UnlockSession either starts the receiver or authenticates an existing one.
// The export capability belongs exclusively to the caller, never to Client.
func UnlockSession(dir, pass string, current *Client) (*Client, *vault.FileAccess, error) {
	b, access, e := vault.Unlock(dir, pass, "解锁本机 SendDock，在退出或手动锁定前查看、收发和导出文件")
	if e != nil {
		return nil, nil, e
	}
	defer clear(b)
	if current == nil {
		current, e = loadProfile(dir, b)
	} else {
		e = current.verifyProfile(b)
	}
	if e != nil {
		access.Close()
		return nil, nil, e
	}
	return current, access, nil
}

func loadProfile(dir string, b []byte) (*Client, error) {
	var cfg Config
	if json.Unmarshal(b, &cfg) != nil {
		return nil, errors.New("本机设备配置已损坏")
	}
	c, e := fromConfig(dir, cfg)
	if e != nil {
		return nil, e
	}
	if d, err := os.ReadFile(filepath.Join(dir, "directory.signed")); err == nil {
		var saved proto.Directory
		if json.Unmarshal(d, &saved) != nil {
			return nil, errors.New("本机设备名单已损坏")
		}
		if e = c.acceptDirectory(saved, false); e != nil {
			return nil, e
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if e = c.restoreRoute(); e != nil {
		c.Close()
		return nil, e
	}
	return c, nil
}
func (c *Client) Reauthenticate(pass, reason string) error {
	b, e := vault.Open(c.Dir, pass, reason, false)
	if e != nil {
		return e
	}
	defer clear(b)
	return c.verifyProfile(b)
}
func (c *Client) verifyProfile(b []byte) error {
	var cfg Config
	if json.Unmarshal(b, &cfg) != nil || cfg.ID != c.Config.ID || cfg.Root != c.Config.Root || cfg.Member != c.Config.Member {
		return errors.New("保险库与当前设备不一致")
	}
	return nil
}
func fromConfig(dir string, cfg Config) (*Client, error) {
	if !cfg.Member.Valid() || cfg.ID != cfg.Member.ID || cfg.Token == "" || !filepath.IsAbs(cfg.Inbox) || len(cfg.Signing) != ed25519.PrivateKeySize ||
		proto.SigningKey(cfg.Signing) != cfg.Member.Verify || cfg.Root == "" || cfg.Member.Owner && cfg.Member.Verify != cfg.Root {
		return nil, errors.New("设备身份不匹配")
	}
	if _, e := validateServer(cfg.Server); e != nil {
		return nil, e
	}
	if cfg.Private != "" {
		if _, e := validateServer(cfg.Private); e != nil {
			return nil, e
		}
	}
	identity, e := age.ParseHybridIdentity(cfg.MetaSecret)
	if e != nil || identity.Recipient().String() != cfg.Member.MetaKey {
		return nil, errors.New("本机元数据密钥无效")
	}
	if e = rootDirs(dir); e != nil {
		return nil, e
	}
	return &Client{Dir: dir, Config: cfg, metadata: identity, http: httpClient(), wake: make(chan struct{}, 1), changing: make(chan struct{}), names: map[string]string{}}, nil
}

type PairOptions struct {
	Dir, Server, Private, Name, Code, Inbox, Method, Pass string
	Bootstrap                                             bool
}

func PairDevice(ctx context.Context, o PairOptions) (*Client, error) {
	server, e := validateServer(o.Server)
	if e != nil {
		return nil, e
	}
	private := ""
	if strings.TrimSpace(o.Private) != "" {
		if private, e = validateServer(o.Private); e != nil {
			return nil, e
		}
	}
	if o.Inbox == "" {
		o.Inbox = DefaultInbox()
	}
	if o.Inbox, e = filepath.Abs(o.Inbox); e != nil {
		return nil, e
	}
	name := strings.TrimSpace(o.Name)
	if !proto.ValidName(name, 64) || strings.Contains(name, ",") {
		return nil, errors.New("请使用简短设备名，不能包含路径、逗号或特殊字符")
	}
	code := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(o.Code)))
	if !o.Bootstrap && len(code) != 26 {
		return nil, errors.New("请输入 26 位一次性配对码，下载码不能用于配对")
	}
	if o.Method == vault.Password {
		if e = vault.ValidPassword(o.Pass); e != nil {
			return nil, e
		}
	} else if o.Method != vault.Mac || !vault.Supported() {
		return nil, errors.New("请指定系统身份验证或独立口令")
	}
	if e = rootDirs(o.Dir); e != nil {
		return nil, e
	}
	lock := flock.New(filepath.Join(o.Dir, "pair.lock"))
	ok, e := lock.TryLock()
	if e != nil {
		return nil, e
	}
	if !ok {
		return nil, errors.New("另一个进程正在配对")
	}
	defer lock.Unlock()
	for _, p := range []string{vault.Path(o.Dir), filepath.Join(o.Dir, "device.json")} {
		if _, e = os.Stat(p); !os.IsNotExist(e) {
			return nil, errors.New("该目录已有设备，请先解锁或改用其他目录")
		}
	}
	if e = os.MkdirAll(o.Inbox, 0700); e != nil {
		return nil, e
	}
	if fi, e := os.Lstat(o.Inbox); e != nil || !fi.IsDir() {
		return nil, errors.New("加密收件箱不能指向符号链接")
	}
	if e = privateDirectory(o.Dir); e != nil {
		return nil, e
	}
	// The hub gets the public keys and a token digest only. It never assigns
	// a signing key, a plaintext name, or the authority for a joining member.
	fkey, e := age.GenerateHybridIdentity()
	if e != nil {
		return nil, e
	}
	mkey, e := age.GenerateHybridIdentity()
	if e != nil {
		return nil, e
	}
	_, sign, e := ed25519.GenerateKey(nil)
	if e != nil {
		return nil, e
	}
	self := proto.Identity{ID: proto.ID(), PublicKey: fkey.Recipient().String(), MetaKey: mkey.Recipient().String(), Verify: proto.SigningKey(sign), Owner: o.Bootstrap}
	cfg := Config{Server: server, Private: private, Inbox: o.Inbox, Name: name, ID: self.ID, Member: self, MetaSecret: mkey.String(), Signing: sign, Token: proto.Token(), Root: self.Verify, Method: o.Method}
	stranger := &Client{Config: Config{Server: server, Private: private}, http: httpClient()}
	defer stranger.Close()
	var offer proto.Offer
	if !o.Bootstrap {
		if e = stranger.JSON(ctx, "POST", "/v1/offer", proto.Offer{Ref: proto.OfferRef(code)}, &offer); e != nil {
			return nil, e
		}
		if !offer.Authentic(code) {
			return nil, errors.New("未通过管理员身份验证，配对已中止")
		}
		cfg.Root = offer.Authority.Verify
	}
	c, e := fromConfig(o.Dir, cfg)
	if e != nil {
		return nil, e
	}
	label := proto.Label{Name: name, Platform: runtime.GOOS}
	var payload any
	path := "/v1/pair"
	if o.Bootstrap {
		d, e := c.signDirectory(1, []proto.Identity{self}, map[string]proto.Label{self.ID: label})
		if e != nil {
			return nil, e
		}
		payload = proto.Pair{Code: code, Directory: d, TokenHash: proto.Digest(cfg.Token)}
	} else {
		authority, e := age.ParseHybridRecipient(offer.Authority.MetaKey)
		if e != nil {
			return nil, e
		}
		enc, e := seal(label, authority)
		if e != nil {
			return nil, e
		}
		req := proto.Enrollment{Member: self, Label: enc, TokenHash: proto.Digest(cfg.Token)}
		req.Seal(code)
		payload = req
		path = "/v1/enroll"
	}
	b, e := json.Marshal(cfg)
	if e != nil {
		return nil, e
	}
	defer clear(b)
	sealed, e := vault.Prepare(cfg.ID, o.Method, o.Pass, b, []byte(fkey.String()))
	if e != nil {
		return nil, e
	}
	// Write a recoverable encrypted identity before the single-use enrollment
	// call. A crash after approval must not strand the sole administrator.
	temp := filepath.Join(o.Dir, "enrolling-"+cfg.ID+".vault")
	if e = proto.Atomic(temp, sealed); e != nil {
		return nil, e
	}
	var accepted bool
	if e = stranger.JSON(ctx, "POST", path, payload, &accepted); e != nil {
		return nil, e
	}
	if !accepted {
		return nil, errors.New("未收到配对确认")
	}
	if e = os.Rename(temp, vault.Path(o.Dir)); e != nil {
		return nil, e
	}
	if e = proto.SyncDir(o.Dir); e != nil {
		return nil, e
	}
	if o.Bootstrap {
		if e = c.acceptDirectory(payload.(proto.Pair).Directory, true); e != nil {
			return nil, e
		}
	}
	return c, nil
}
func privateDirectory(dir string) error {
	st, e := os.Lstat(dir)
	if e != nil {
		return e
	}
	if !st.IsDir() || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
		return errors.New("客户端目录必须是当前用户私有的目录（权限 0700）")
	}
	return nil
}
func (c *Client) signDirectory(version int64, keys []proto.Identity, labels map[string]proto.Label) (proto.Directory, error) {
	var d proto.Directory
	if !c.Config.Member.Owner {
		return d, errors.New("需要管理员设备")
	}
	var to []age.Recipient
	used := map[string]bool{}
	for _, k := range keys {
		l, ok := labels[k.ID]
		if !ok || !proto.ValidName(l.Name, 64) || !proto.ValidName(l.Platform, 64) {
			return d, errors.New("设备名无效")
		}
		if k.Revoked {
			continue
		}
		if used[strings.ToLower(l.Name)] {
			return d, errors.New("名称已存在，请更换设备名并重新申请")
		}
		used[strings.ToLower(l.Name)] = true
		pub, e := age.ParseHybridRecipient(k.MetaKey)
		if e != nil {
			return d, e
		}
		to = append(to, pub)
	}
	enc, e := seal(labels, to...)
	if e != nil {
		return d, e
	}
	d = proto.Directory{Version: version, Keys: keys, Labels: enc}
	d.Sign(c.Config.Signing)
	return d, d.Validate(c.Config.Root)
}
func (c *Client) Invite(ctx context.Context) (proto.Invite, error) {
	var inv proto.Invite
	if !c.Config.Member.Owner {
		return inv, &HTTPError{403, "仅管理员可以添加设备"}
	}
	code := proto.Token()
	o := proto.Offer{Authority: c.Config.Member}
	o.Seal(code)
	if len(code) != 26 {
		return inv, errors.New("邀请初始化失败")
	}
	b, e := seal(code, c.metadata.Recipient())
	if e != nil {
		return inv, e
	}
	p := filepath.Join(c.Dir, "invitations", o.Ref)
	if e = proto.Atomic(p, b); e != nil {
		return inv, e
	}
	if e = c.JSON(ctx, "POST", "/v1/invites", o, &inv); e != nil {
		_ = os.Remove(p)
		return inv, e
	}
	inv.Code = code
	return inv, nil
}
func (c *Client) inspect(p proto.Enrollment) (proto.Approval, error) {
	var a proto.Approval
	if !proto.ValidHash(p.Ref) || p.Expires < proto.Now() || p.Expires > time.Now().Add(18*time.Minute).UnixMilli() {
		return a, errors.New("申请已过期")
	}
	b, e := os.ReadFile(filepath.Join(c.Dir, "invitations", p.Ref))
	var code string
	if e != nil || c.unseal(b, &code) != nil || !p.Authentic(code) {
		return a, errors.New("无法验证该设备申请")
	}
	if e = c.unseal(p.Label, &a.Label); e != nil || !proto.ValidName(a.Name, 64) || !proto.ValidName(a.Platform, 64) {
		return a, errors.New("设备名称无法验证")
	}
	a.ID = p.Member.ID
	a.Code = p.Member.Fingerprint()
	a.Expires = p.Expires
	return a, nil
}
func (c *Client) Admin(ctx context.Context, target, action, fingerprint string) error {
	if !proto.ValidID(target) || !c.Config.Member.Owner || target == c.Config.ID {
		return errors.New("无法更改此设备")
	}
	var s proto.Snapshot
	if e := c.JSON(ctx, "GET", "/v1/state", nil, &s); e != nil {
		return e
	}
	if s.Directory == nil {
		return errors.New("缺少管理员签名")
	}
	if e := c.acceptDirectory(*s.Directory, true); e != nil {
		return e
	}
	c.trustMu.Lock()
	labels := map[string]proto.Label{}
	for id, l := range c.labels {
		labels[id] = l
	}
	keys := append([]proto.Identity(nil), c.keys.Keys...)
	version := c.keys.Version
	c.trustMu.Unlock()
	update := proto.DirectoryUpdate{Action: action, Target: target}
	var ref string
	switch action {
	case "revoke":
		found := false
		for i, k := range keys {
			if k.ID == target && !k.Owner && !k.Revoked {
				keys[i].Revoked = true
				found = true
			}
		}
		if !found {
			return errors.New("设备不在活动列表内")
		}
	case "approve", "reject":
		for _, p := range s.Requests {
			if p.Member.ID != target {
				continue
			}
			ref = p.Ref
			if action == "reject" {
				break
			}
			a, e := c.inspect(p)
			if e != nil {
				return e
			}
			if fingerprint != a.Code {
				return errors.New("设备指纹不一致，请重新核对")
			}
			labels[target] = a.Label
			keys = append(keys, p.Member)
			break
		}
		if !proto.ValidHash(ref) {
			return errors.New("申请已过期或已处理")
		}
	default:
		return errors.New("未知设备操作")
	}
	var e error
	if action != "reject" {
		if update.Directory, e = c.signDirectory(version+1, keys, labels); e != nil {
			return e
		}
	}
	if e = c.JSON(ctx, "POST", "/v1/directory", update, nil); e != nil {
		return e
	}
	if ref != "" {
		_ = os.Remove(filepath.Join(c.Dir, "invitations", ref))
	}
	if action != "reject" {
		if e = c.acceptDirectory(update.Directory, true); e != nil {
			return e
		}
	}
	c.Wake()
	return nil
}

// A declined/expired, never-authorized device can reuse its local keychain
// identity. A revoked device cannot use this to re-enter the roster.
func (c *Client) NeverApproved() bool {
	c.trustMu.Lock()
	defer c.trustMu.Unlock()
	if c.Config.Member.Owner || c.keys.Version != 0 {
		return false
	}
	_, e := os.Lstat(filepath.Join(c.Dir, "directory.signed"))
	return os.IsNotExist(e)
}
func (c *Client) Reapply(ctx context.Context, code string) error {
	if !c.NeverApproved() {
		return errors.New("仅从未获批的设备可以重新申请")
	}
	if _, e := c.State(ctx); Status(e) != 401 {
		return errors.New("当前申请仍有效或服务未连接，请稍后重试")
	}
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	if len(code) != 26 {
		return errors.New("请使用新的 26 位配对码")
	}
	var offer proto.Offer
	if e := c.JSON(ctx, "POST", "/v1/offer", proto.Offer{Ref: proto.OfferRef(code)}, &offer); e != nil {
		return e
	}
	if !offer.Authentic(code) || offer.Authority.Verify != c.Config.Root {
		return errors.New("新的邀请不属于原管理员")
	}
	pub, e := age.ParseHybridRecipient(offer.Authority.MetaKey)
	if e != nil {
		return e
	}
	label, e := seal(proto.Label{Name: c.Config.Name, Platform: runtime.GOOS}, pub)
	if e != nil {
		return e
	}
	req := proto.Enrollment{Member: c.Config.Member, TokenHash: proto.Digest(c.Config.Token), Label: label}
	req.Seal(code)
	var accepted bool
	if e = c.JSON(ctx, "POST", "/v1/enroll", req, &accepted); e != nil {
		return e
	}
	if !accepted {
		return errors.New("申请未被接受")
	}
	c.signal()
	return nil
}
