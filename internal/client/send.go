package client

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
	"senddock/internal/proto"
)

// A copy of identifying metadata inside the encrypted stream prevents mixing
// up a content file with a different task or changing its filename in transit.
type binding struct{ ID, From, Name string }
type Pending struct {
	proto.Meta
	Created int64  `json:"created"`
	Error   string `json:"error,omitempty"`
}

func (c *Client) out(id, ext string) string   { return filepath.Join(c.Dir, "outbox", id+ext) }
func (c *Client) receipt(id string) string    { return filepath.Join(c.Dir, "receipts", id+".json") }
func (c *Client) localError(id string) string { return filepath.Join(c.Dir, "local-errors", id) }
func (c *Client) Pending() ([]Pending, error) {
	items := []Pending{}
	list, err := os.ReadDir(filepath.Join(c.Dir, "outbox"))
	if err != nil {
		return nil, err
	}
	for _, f := range list {
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || !proto.ValidID(id) {
			continue
		}
		data, e := os.ReadFile(c.out(id, ".json"))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		var p Pending
		if json.Unmarshal(data, &p) != nil || p.ID != id || proto.Validate(p.Meta) != nil {
			return nil, fmt.Errorf("待上传任务 %s 元数据损坏", id)
		}
		if !p.Meta.ValidSignature(c.Config.Member) {
			return nil, errors.New("本机队列签名校验失败")
		}
		if p.Name, e = c.confidentialName(p.Meta); e != nil {
			return nil, e
		}
		if b, err := os.ReadFile(c.localError(id)); err == nil {
			p.Error = string(b)
		}
		items = append(items, p)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Created < items[j].Created })
	return items, nil
}

func resolve(s proto.Snapshot, targets []string) ([]string, []age.Recipient, error) {
	ids := []string{}
	var recipients []age.Recipient
	seen := map[string]bool{}
	for _, t := range targets {
		t = strings.TrimSpace(t)
		var found *proto.Device
		for i := range s.Devices {
			d := s.Devices[i]
			if d.Revoked {
				continue
			}
			if d.ID == t {
				found = &d
				break
			}
			if strings.EqualFold(d.Name, t) {
				found = &d
			}
		}
		if found == nil || found.ID == s.Self || seen[found.ID] || !proto.ValidID(found.ID) {
			return nil, nil, fmt.Errorf("未知、重复或本机目标 %q，请检查设备列表", t)
		}
		k, err := age.ParseHybridRecipient(found.PublicKey)
		if err != nil {
			return nil, nil, errors.New("接收端的加密公钥无效")
		}
		ids = append(ids, found.ID)
		seen[found.ID] = true
		recipients = append(recipients, k)
	}
	if len(ids) == 0 || len(ids) > 32 {
		return nil, nil, errors.New("请选择 1 到 32 台接收设备")
	}
	return ids, recipients, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// Queue encrypts directly into a durable outbox. A pending item is visible to
// the worker only after both the encrypted file and the manifest are synced.
func (c *Client) Queue(ctx context.Context, s proto.Snapshot, targets []string, name string, src io.Reader, expected int64) (p Pending, err error) {
	if !proto.ValidName(name, 220) {
		return p, errors.New("请使用不含路径符、控制字符的普通文件名（最长 220 字节）")
	}
	if expected > s.Limit || s.Limit <= 0 || s.Limit > 1<<50 {
		return p, errors.New("超出单文件上限")
	}
	if expected >= 0 {
		if free := proto.Available(c.Dir); free >= 0 && free < expected+16<<20 {
			return p, errors.New("本机空间不足，无法准备加密文件")
		}
	}
	ids, keys, e := resolve(s, targets)
	if e != nil {
		return p, e
	}
	for i, id := range ids {
		k, _, ok := c.person(id)
		if !ok || k.Revoked || k.PublicKey != s.Device(id).PublicKey {
			return p, errors.New("收件公钥未通过管理员签名校验")
		}
		keys[i], e = age.ParseHybridRecipient(k.PublicKey)
		if e != nil {
			return p, e
		}
	}
	p = Pending{Meta: proto.Meta{ID: proto.ID(), Name: name, To: ids}, Created: proto.Now()}
	path := c.out(p.ID, ".age")
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return p, e
	}
	defer func() {
		f.Close()
		if err != nil {
			if _, e := os.Stat(c.out(p.ID, ".json")); os.IsNotExist(e) {
				os.Remove(path)
			}
		}
	}()
	hash := sha256.New()
	writer, e := age.Encrypt(io.MultiWriter(f, hash), keys...)
	if e != nil {
		return p, e
	}
	header, _ := json.Marshal(binding{p.ID, c.Config.ID, name})
	if e = binary.Write(writer, binary.BigEndian, uint32(len(header))); e != nil {
		return p, e
	}
	if _, e = writer.Write(header); e != nil {
		return p, e
	}
	p.Size, e = io.Copy(writer, io.LimitReader(contextReader{ctx, src}, s.Limit+1))
	if e != nil {
		return p, e
	}
	if p.Size > s.Limit {
		return p, errors.New("超出单文件上限")
	}
	if expected >= 0 && expected != p.Size {
		return p, errors.New("读取过程中文件大小发生变化，请重新发送")
	}
	if e = writer.Close(); e != nil {
		return p, e
	}
	if e = f.Sync(); e != nil {
		return p, e
	}
	info, e := f.Stat()
	if e != nil {
		return p, e
	}
	p.Bytes = info.Size()
	if e = f.Close(); e != nil {
		return p, e
	}
	p.Hash = hex.EncodeToString(hash.Sum(nil))
	if e = proto.Validate(p.Meta); e != nil {
		return p, e
	}
	if e = proto.SyncDir(filepath.Dir(path)); e != nil {
		return p, e
	}
	if e = c.sealName(&p.Meta); e != nil {
		return p, e
	}
	disk := p
	disk.Meta = p.Meta.Wire()
	data, _ := json.Marshal(disk)
	if e = proto.Atomic(c.out(p.ID, ".json"), data); e != nil {
		return p, e
	}
	c.Wake()
	return p, nil
}

func (c *Client) QueueFile(ctx context.Context, s proto.Snapshot, targets []string, path string) (Pending, error) {
	var zero Pending
	p, e := filepath.Abs(path)
	if e != nil {
		return zero, e
	}
	info, e := os.Lstat(p)
	if e != nil {
		return zero, e
	}
	state, e := filepath.EvalSymlinks(c.Dir)
	if e != nil {
		return zero, e
	}
	state, _ = filepath.Abs(state)
	real, e := filepath.EvalSymlinks(p)
	if e != nil {
		return zero, e
	}
	inside := func(parent, file string) bool {
		rel, e := filepath.Rel(parent, file)
		return e == nil && filepath.IsLocal(rel)
	}
	if inside(state, real) || info.IsDir() && inside(real, state) {
		return zero, errors.New("为保护设备密钥，不能发送配置目录或其上级目录")
	}
	if info.Mode().IsRegular() {
		f, e := os.Open(p)
		if e != nil {
			return zero, e
		}
		defer f.Close()
		return c.Queue(ctx, s, targets, info.Name(), f, info.Size())
	}
	if !info.IsDir() {
		return zero, errors.New("只支持普通文件和文件夹，不能发送链接或特殊设备")
	}
	r, w := io.Pipe()
	defer r.Close()
	go func() {
		z := zip.NewWriter(w)
		e := filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("目录中含有符号链接 %q，请移除链接后再打包", d.Name())
			}
			fi, e := d.Info()
			if e != nil {
				return e
			}
			if !fi.IsDir() && !fi.Mode().IsRegular() {
				return errors.New("目录含非常规文件")
			}
			rel, e := filepath.Rel(filepath.Dir(p), path)
			if e != nil || !filepath.IsLocal(rel) || strings.Contains(filepath.ToSlash(rel), "\\") {
				return errors.New("目录项不安全")
			}
			hdr, e := zip.FileInfoHeader(fi)
			if e != nil {
				return e
			}
			hdr.Name = filepath.ToSlash(rel)
			if fi.IsDir() {
				hdr.Name += "/"
			}
			out, e := z.CreateHeader(hdr)
			if e != nil || fi.IsDir() {
				return e
			}
			src, e := os.Open(path)
			if e != nil {
				return e
			}
			defer src.Close()
			n, e := io.Copy(out, contextReader{ctx, src})
			if e == nil && n != fi.Size() {
				return fmt.Errorf("打包时文件 %s 有变化", d.Name())
			}
			return e
		})
		if ce := z.Close(); e == nil {
			e = ce
		}
		w.CloseWithError(e)
	}()
	return c.Queue(ctx, s, targets, info.Name()+".zip", r, -1)
}

func (c *Client) forget(id string) error {
	if !proto.ValidID(id) {
		return errors.New("无效任务")
	}
	for _, p := range []string{c.out(id, ".json"), c.out(id, ".age"), c.localError(id)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	c.signal()
	return nil
}
func (c *Client) Discard(ctx context.Context, id string) error {
	if !proto.ValidID(id) {
		return errors.New("无效任务")
	}
	c.uploadMu.Lock()
	defer c.uploadMu.Unlock()
	if _, e := os.Stat(c.out(id, ".json")); e != nil {
		return e
	}
	// Cancel any partially created remote task before discarding the local copy.
	var j proto.Job
	err := c.JSON(ctx, "GET", "/v1/jobs/"+id, nil, &j)
	if err == nil && j.Stage == proto.Uploading && j.From == c.Config.ID {
		err = c.Action(ctx, id, "cancel")
	}
	if err != nil && Status(err) != 404 && Status(err) != 401 {
		return err
	}
	return c.forget(id)
}
func (c *Client) Upload(ctx context.Context, p Pending) (j proto.Job, err error) {
	c.uploadMu.Lock()
	defer c.uploadMu.Unlock()
	if !proto.ValidID(p.ID) {
		return j, errors.New("任务标识不合法")
	}
	if _, e := os.Stat(c.out(p.ID, ".json")); e != nil {
		if os.IsNotExist(e) {
			e = c.JSON(ctx, "GET", "/v1/jobs/"+p.ID, nil, &j)
		}
		return j, e
	}
	defer func() {
		if err != nil && ctx.Err() == nil {
			if _, e := os.Stat(c.out(p.ID, ".json")); e == nil {
				_ = proto.Atomic(c.localError(p.ID), []byte(proto.Check(err).Error()))
			}
			c.signal()
		}
	}()
	base := "/v1/jobs/" + p.ID
	if !p.ValidSignature(c.Config.Member) {
		return j, errors.New("本地发件签名无效")
	}
	if e := c.refreshDirectory(ctx); e != nil {
		return j, e
	}
	for _, id := range p.To {
		if k, _, ok := c.person(id); !ok || k.Revoked {
			return j, errors.New("收件设备已撤销，已停止上传")
		}
	}
	if e := c.JSON(ctx, "POST", "/v1/jobs", p.Meta.Wire(), &j); e != nil {
		return j, e
	}
	if j.Signature != p.Signature || !j.Meta.ValidSignature(c.Config.Member) {
		return j, errors.New("暂存确认不属于本次投递")
	}
	if j.Stage == proto.Canceled || j.Stage == proto.Expired {
		_ = c.forget(p.ID)
		return j, errors.New("该任务已取消或过期")
	}
	if j.Stage == proto.Uploading {
		if e := c.uploadChunks(ctx, base+"/content", p); e != nil {
			return j, e
		}
		if e := c.JSON(ctx, "POST", base+"/commit", nil, &j); e != nil {
			return j, e
		}
	}
	if j.ID != p.ID || j.StoredAt == 0 || j.Hash != p.Hash || j.Offset != p.Bytes || j.Signature != p.Signature || !j.Meta.ValidSignature(c.Config.Member) {
		return j, errors.New("未取得有效暂存回执，本地加密副本已保留")
	}
	j.Name = p.Name
	j.SenderName = c.Config.Name
	return j, c.forget(p.ID)
}
func (c *Client) uploadChunks(parent context.Context, path string, p Pending) error {
	f, e := os.Open(c.out(p.ID, ".age"))
	if e != nil {
		return e
	}
	defer f.Close()
	headers := map[string]string{"Tus-Resumable": proto.Tus}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	res, e := c.do(ctx, "HEAD", path, nil, headers)
	if e != nil {
		cancel()
		return e
	}
	res.Body.Close()
	cancel()
	off, e := strconv.ParseInt(res.Header.Get("Upload-Offset"), 10, 64)
	if e != nil || off < 0 || off > p.Bytes || res.Header.Get("Upload-Length") != strconv.FormatInt(p.Bytes, 10) {
		return errors.New("服务器续传位置无效")
	}
	if _, e = f.Seek(off, 0); e != nil {
		return e
	}
	headers["Content-Type"] = "application/offset+octet-stream"
	buf := make([]byte, min(int64(proto.Chunk), p.Bytes))
	for off < p.Bytes {
		part := buf[:min(p.Bytes-off, int64(len(buf)))]
		if _, err := io.ReadFull(f, part); err != nil {
			return err
		}
		headers["Upload-Offset"] = strconv.FormatInt(off, 10)
		ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
		res, e := c.do(ctx, "PATCH", path, part, headers)
		if e != nil {
			cancel()
			return e
		}
		res.Body.Close()
		cancel()
		off += int64(len(part))
		if res.Header.Get("Upload-Offset") != strconv.FormatInt(off, 10) {
			return errors.New("服务器未确认本分块")
		}
	}
	return nil
}
