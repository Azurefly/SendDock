package client

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"filippo.io/age"
	"github.com/gofrs/flock"
	"senddock/internal/proto"
)

func (c *Client) refreshDirectory(ctx context.Context) error {
	var dir proto.Directory
	if e := c.JSON(ctx, "GET", "/v1/directory", nil, &dir); e != nil {
		return e
	}
	return c.acceptDirectory(dir, true)
}
func (c *Client) acceptDirectory(d proto.Directory, persist bool) error {
	c.trustMu.Lock()
	defer c.trustMu.Unlock()
	if c.keys.Version != 0 && reflect.DeepEqual(c.keys, d) {
		return nil
	}
	if e := d.Validate(c.Config.Root); e != nil {
		return e
	}
	item, ok := d.Find(c.Config.ID)
	if !ok || item != c.Config.Member {
		return errors.New("管理员未授权本机，已停止传输")
	}
	stale := errors.New("设备名单版本倒退或身份被替换，已阻止传输")
	if d.Version <= c.keys.Version {
		return stale
	}
	for _, old := range c.keys.Keys {
		k, ok := d.Find(old.ID)
		if !ok || old.Revoked && !k.Revoked {
			return stale
		}
		old.Revoked = k.Revoked
		if k != old {
			return stale
		}
	}
	var labels map[string]proto.Label
	if e := c.unseal(d.Labels, &labels); e != nil {
		return e
	}
	for _, k := range d.Keys {
		label, ok := labels[k.ID]
		if !ok || !proto.ValidName(label.Name, 64) || !proto.ValidName(label.Platform, 64) {
			return errors.New("设备名标签损坏")
		}
		if k.ID == c.Config.ID && label.Name != c.Config.Name {
			return errors.New("本机名称不匹配")
		}
	}
	if persist {
		lock := flock.New(filepath.Join(c.Dir, "trust.lock"))
		if e := lock.Lock(); e != nil {
			return e
		}
		defer lock.Unlock()
		path := filepath.Join(c.Dir, "directory.signed")
		if b, e := os.ReadFile(path); e == nil {
			var old proto.Directory
			if json.Unmarshal(b, &old) != nil || old.Version > d.Version || old.Version == d.Version && !reflect.DeepEqual(old, d) {
				return stale
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		b, _ := json.Marshal(d)
		if e := proto.Atomic(path, b); e != nil {
			return e
		}
	}
	c.keys = d
	c.labels = labels
	return nil
}
func (c *Client) person(id string) (proto.Identity, proto.Label, bool) {
	c.trustMu.Lock()
	defer c.trustMu.Unlock()
	k, ok := c.keys.Find(id)
	return k, c.labels[id], ok
}
func (c *Client) confidentialName(m proto.Meta) (string, error) {
	key := m.Signature
	c.cacheMu.Lock()
	name, ok := c.names[key]
	c.cacheMu.Unlock()
	if ok {
		return name, nil
	}
	var item struct{ ID, Name string }
	if e := c.unseal(m.Sealed, &item); e != nil || item.ID != m.ID || !proto.ValidName(item.Name, 220) {
		return "", errors.New("文件名元数据校验失败")
	}
	c.cacheMu.Lock()
	if len(c.names) > 2048 {
		clear(c.names)
	}
	c.names[key] = item.Name
	c.cacheMu.Unlock()
	return item.Name, nil
}
func (c *Client) sealName(m *proto.Meta) error {
	recipients := []age.Recipient{c.metadata.Recipient()}
	for _, id := range m.To {
		who, _, ok := c.person(id)
		if !ok || who.Revoked {
			return errors.New("接收设备未获授权")
		}
		public, e := age.ParseHybridRecipient(who.MetaKey)
		if e != nil {
			return e
		}
		recipients = append(recipients, public)
	}
	var e error
	m.Sealed, e = seal(struct{ ID, Name string }{m.ID, m.Name}, recipients...)
	if e != nil {
		return e
	}
	m.Sign(c.Config.ID, c.Config.Signing)
	return nil
}

// Names are resolved only after checking the signed roster and manifest.
// A third approved observer sees activity without seeing the filename.
func (c *Client) checkJob(j *proto.Job, incoming bool) error {
	sender, label, ok := c.person(j.From)
	if !ok || !j.Meta.ValidSignature(sender) || proto.Validate(j.Meta.Wire()) != nil || len(j.To) != len(j.Deliveries) {
		return errors.New("发送端身份或文件签名无效")
	}
	if incoming && sender.Revoked {
		return errors.New("发送端已撤销，拒绝自动收件")
	}
	j.SenderName = label.Name
	j.Name = "保密文件 · " + j.ID[:8]
	if j.From == c.Config.ID || slices.Contains(j.To, c.Config.ID) {
		name, e := c.confidentialName(j.Meta)
		if e != nil {
			return e
		}
		j.Name = name
	}
	for i, id := range j.To {
		to, _, found := c.person(id)
		d := &j.Deliveries[i]
		if !found || d.Device != id || d.Offset < 0 || d.Offset > j.Bytes {
			return errors.New("收件身份或进度异常")
		}
		if d.State == proto.Saved {
			if d.Offset != j.Bytes || !j.CheckReceipt(to, d.Proof) {
				return errors.New("签收回执没有通过收件设备签名校验")
			}
			d.Location = "加密收件箱"
		} else if j.Stage == proto.Completed {
			return errors.New("缺少有效签收回执")
		}
	}
	return nil
}

func (c *Client) State(ctx context.Context) (proto.Snapshot, error) {
	var s proto.Snapshot
	if e := c.JSON(ctx, "GET", "/v1/state", nil, &s); e != nil {
		return s, e
	}
	if s.Self != c.Config.ID || s.Directory == nil || s.Device(s.Self) == nil {
		return s, errors.New("传输中心未返回本机可信身份")
	}
	if e := c.acceptDirectory(*s.Directory, true); e != nil {
		return s, e
	}
	seen := map[string]bool{}
	for i := range s.Devices {
		d := &s.Devices[i]
		key, label, ok := c.person(d.ID)
		if !ok || seen[d.ID] || d.Owner != key.Owner || d.Revoked != key.Revoked || !d.Revoked && d.PublicKey != key.PublicKey {
			return s, errors.New("设备公钥与管理员签名不符，已拒绝传输")
		}
		seen[d.ID] = true
		d.Name = label.Name
		d.Platform = label.Platform
		d.MetaKey = key.MetaKey
		d.Verify = key.Verify
	}
	if len(seen) != len(s.Directory.Keys) {
		return s, errors.New("设备清单不完整")
	}
	for i := range s.Jobs {
		if e := c.checkJob(&s.Jobs[i], false); e != nil {
			return s, e
		}
	}
	s.Approvals = nil
	if c.Config.Member.Owner {
		for _, p := range s.Requests {
			a, e := c.inspect(p)
			if e != nil {
				continue
			}
			s.Approvals = append(s.Approvals, a)
		}
	}
	s.Directory = nil
	s.Requests = nil
	return s, nil
}
