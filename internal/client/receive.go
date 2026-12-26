package client

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"filippo.io/age"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"senddock/internal/proto"
	"senddock/internal/vault"
	"sort"
	"strings"
	"time"
)

type Receipt struct {
	ID       string     `json:"id"`
	From     string     `json:"from"`
	Meta     proto.Meta `json:"manifest"`
	Proof    string     `json:"proof"`
	Saved    int64      `json:"saved"`
	Exported int64      `json:"exported,omitempty"`
}
type LocalFile struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	Name     string `json:"name"`
	Sender   string `json:"sender"`
	Size     int64  `json:"size"`
	Saved    int64  `json:"saved"`
	Exported int64  `json:"exported,omitempty"`
}
type ExportedFile struct{ ID, Folder, Filename, Hash, CipherHash string }

func (r ExportedFile) Location() string { return r.Folder + "/" + r.Filename }
func (r Receipt) job() proto.Job {
	j := proto.Job{Meta: r.Meta, From: r.From}
	for _, id := range j.To {
		j.Deliveries = append(j.Deliveries, proto.Delivery{Device: id})
	}
	return j
}
func (c *Client) ReadReceipt(id string) (r Receipt, e error) {
	if !proto.ValidID(id) {
		return r, errors.New("任务 ID 无效")
	}
	b, e := os.ReadFile(c.receipt(id))
	if e != nil {
		return r, e
	}
	if json.Unmarshal(b, &r) != nil || r.ID != id || r.Meta.ID != id || !r.job().CheckReceipt(c.Config.Member, r.Proof) {
		return r, errors.New("加密收件回执无效")
	}
	return r, nil
}
func (c *Client) part(id string) string { return filepath.Join(c.Dir, "parts", id+".part") }
func (c *Client) report(ctx context.Context, j proto.Job, p proto.Report) error {
	return c.JSON(ctx, "POST", "/v1/jobs/"+j.ID+"/report", p, nil)
}

var errPaused = errors.New("本机已暂停接收")

type diskError struct{ err error }

func (d *diskError) Error() string { return d.err.Error() }
func (d *diskError) Unwrap() error { return d.err }
func (c *Client) download(ctx context.Context, j proto.Job, path string) error {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return &diskError{e}
	}
	defer f.Close()
	n, e := f.Seek(0, io.SeekEnd)
	if e != nil {
		return &diskError{e}
	}
	if n > j.Bytes {
		if e = f.Truncate(0); e != nil {
			return &diskError{e}
		}
		n = 0
	}
	progress := func() error { return c.report(ctx, j, proto.Report{State: proto.Receiving, Offset: n}) }
	if e = progress(); e != nil {
		return e
	}
	buf := make([]byte, 64<<10)
	last := time.Now()
	for n < j.Bytes {
		if c.Paused() {
			return errPaused
		}
		end := min(n+int64(proto.Chunk), j.Bytes) - 1
		headers := map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", n, end)}
		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		resp, err := c.do(reqCtx, "GET", "/v1/jobs/"+j.ID+"/content", nil, headers)
		if err != nil {
			cancel()
			return err
		}
		err = func() error {
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", n, end, j.Bytes) {
				return errors.New("服务器或代理未正确传递 Range 响应")
			}
			for n <= end {
				if c.Paused() {
					return errPaused
				}
				part := buf[:min(int64(len(buf)), end+1-n)]
				if _, e := io.ReadFull(resp.Body, part); e != nil {
					return e
				}
				if _, e := f.WriteAt(part, n); e != nil {
					return &diskError{e}
				}
				n += int64(len(part))
				if n > end || time.Since(last) > 1500*time.Millisecond {
					if e := f.Sync(); e != nil {
						return &diskError{e}
					}
					if e := progress(); e != nil {
						return e
					}
					last = time.Now()
				}
			}
			return nil
		}()
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}
func dirSync(root *os.Root) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, e := root.Open(".")
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func inboxDir(base, folder string) (*os.Root, error) {
	if !proto.ValidName(folder, 64) {
		return nil, errors.New("设备目录名不合法")
	}
	if e := os.MkdirAll(base, 0700); e != nil {
		return nil, e
	}
	if st, e := os.Lstat(base); e != nil || !st.IsDir() {
		return nil, errors.New("导出目录不能是符号链接")
	}
	root, e := os.OpenRoot(base)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	if e = root.Mkdir(folder, 0700); e != nil && !os.IsExist(e) {
		return nil, e
	}
	st, e := root.Lstat(folder)
	if e != nil {
		return nil, e
	}
	if !st.IsDir() {
		return nil, errors.New("收件路径已被文件或链接占用")
	}
	if e = dirSync(root); e != nil {
		return nil, e
	}
	return root.OpenRoot(folder)
}

// Use hard link creation for atomic no-clobber publication. Some filesystems
// lack links; there we still enforce exclusive creation and never overwrite.
func publish(ctx context.Context, root *os.Root, temp, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := root.Link(temp, name)
	if err == nil || os.IsExist(err) {
		return err
	}
	src, e := root.Open(temp)
	if e != nil {
		return e
	}
	defer src.Close()
	dst, e := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	if _, e = io.Copy(dst, contextReader{ctx, src}); e == nil {
		e = dst.Sync()
	}
	ce := dst.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		_ = root.Remove(name)
	}
	return e
}
func (c *Client) decrypt(ctx context.Context, j proto.Job, f *os.File, root *os.Root, identity *age.HybridIdentity) (rec ExportedFile, err error) {
	hash, err := proto.HashReader(contextReader{ctx, f})
	if ctx.Err() != nil {
		return rec, ctx.Err()
	}
	if err != nil || hash != j.Hash {
		return rec, errors.New("加密收件内容已变化，未导出明文")
	}
	if _, err = f.Seek(0, 0); err != nil {
		return rec, err
	}
	rd, err := age.Decrypt(f, identity)
	if err != nil {
		return rec, errors.New("无法使用本机密钥解密")
	}
	var l uint32
	if err = binary.Read(rd, binary.BigEndian, &l); err != nil || l > 4096 {
		return rec, errors.New("加密文件头无效")
	}
	b := make([]byte, l)
	var info binding
	if _, err = io.ReadFull(rd, b); err != nil || json.Unmarshal(b, &info) != nil || info != (binding{j.ID, j.From, j.Name}) {
		return rec, errors.New("任务与加密文件不匹配")
	}
	tmp := ".senddock-" + proto.ID() + ".tmp"
	dst, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return rec, err
	}
	defer root.Remove(tmp)
	plain := sha256.New()
	n, err := io.Copy(io.MultiWriter(plain, dst), io.LimitReader(contextReader{ctx, rd}, j.Size+1))
	if err == nil {
		err = dst.Sync()
	}
	ce := dst.Close()
	if err != nil {
		return rec, err
	}
	if ce != nil {
		return rec, ce
	}
	if n != j.Size {
		return rec, errors.New("解密后的长度不一致")
	}
	rec = ExportedFile{ID: j.ID, Folder: j.SenderName, Hash: hex.EncodeToString(plain.Sum(nil)), CipherHash: j.Hash}
	// OS launchers and scripts are exported with an inert final extension.
	// They are never executed or opened by the receipt path.
	switch strings.ToLower(filepath.Ext(j.Name)) {
	case ".desktop", ".lnk", ".url", ".webloc", ".scf", ".cmd", ".command", ".bat", ".exe", ".msi", ".scr", ".com", ".hta", ".vbs", ".ps1", ".reg", ".appref-ms", ".pif", ".cpl", ".js", ".jse", ".wsf", ".wsh", ".chm", ".jar", ".dmg", ".pkg", ".sh", ".bash", ".zsh", ".fish", ".workflow", ".mobileconfig":
		j.Name += ".download"
	}
	ext := filepath.Ext(j.Name)
	// Preserve the original and any previously exported copies.
	for i := 1; i <= 10000; i++ {
		rec.Filename = j.Name
		if i > 1 {
			rec.Filename = fmt.Sprintf("%s (%d)%s", j.Name[:len(j.Name)-len(ext)], i, ext)
		}
		if _, e := root.Lstat(rec.Filename); e == nil {
			continue
		} else if !os.IsNotExist(e) {
			return rec, e
		}
		if err = publish(ctx, root, tmp, rec.Filename); os.IsExist(err) {
			continue
		} else if err != nil {
			return rec, err
		}
		return rec, dirSync(root)
	}
	return rec, errors.New("同名文件过多，请整理本机收件箱")
}

// Incoming files are committed as authenticated ciphertext. No payload
// identity is held by the background client and receipt retries never export.
func (c *Client) inboxRoot() (*os.Root, error) {
	if st, e := os.Lstat(c.Config.Inbox); e != nil || !st.IsDir() {
		return nil, errors.New("加密收件箱不可用或指向符号链接")
	}
	return os.OpenRoot(c.Config.Inbox)
}
func (c *Client) encrypted(id string) (*os.File, error) {
	if !proto.ValidID(id) {
		return nil, errors.New("无效文件编号")
	}
	root, e := c.inboxRoot()
	if e != nil {
		return nil, e
	}
	defer root.Close()
	name := id + ".age"
	st, e := root.Lstat(name)
	if e != nil {
		return nil, e
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("密文文件类型异常")
	}
	return root.Open(name)
}
func (c *Client) commitEncrypted(j proto.Job, path string) error {
	hash, e := proto.HashFile(path)
	if e != nil {
		return e
	}
	if hash != j.Hash {
		_ = os.Remove(path)
		return errors.New("文件校验失败，请重试下载")
	}
	root, e := c.inboxRoot()
	if e != nil {
		return e
	}
	defer root.Close()
	name := j.ID + ".age"
	if f, e := c.encrypted(j.ID); e == nil {
		existing, er := proto.HashReader(f)
		f.Close()
		if er != nil || existing != hash {
			return errors.New("加密收件箱中已有不同的同名文件")
		}
		return dirSync(root)
	} else if !os.IsNotExist(e) {
		return e
	}
	src, e := os.Open(path)
	if e != nil {
		return e
	}
	defer src.Close()
	tmp := ".sd-" + proto.ID() + ".tmp"
	dst, e := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer root.Remove(tmp)
	h := sha256.New()
	_, e = io.Copy(io.MultiWriter(h, dst), src)
	if e == nil {
		e = dst.Sync()
	}
	ce := dst.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	if hex.EncodeToString(h.Sum(nil)) != hash {
		return errors.New("复制密文时文件发生变化")
	}
	if e = publish(context.Background(), root, tmp, name); e != nil {
		return e
	}
	return dirSync(root)
}
func (c *Client) Receive(ctx context.Context, j proto.Job) error {
	c.receiveMu.Lock()
	defer c.receiveMu.Unlock()
	if e := c.checkJob(&j, true); e != nil {
		return e
	}
	t := j.Delivery(c.Config.ID)
	if j.Stage != proto.Stored || t == nil || (t.State != proto.Waiting && t.State != proto.Receiving) {
		return errors.New("没有待接收的投递")
	}
	if c.Paused() {
		return errPaused
	}
	path := c.part(j.ID)
	fail := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var off int64
		if st, e := os.Stat(path); e == nil {
			off = min(st.Size(), j.Bytes)
		}
		_ = proto.Atomic(c.localError(j.ID), []byte(proto.Check(err).Error()))
		_ = c.report(ctx, j, proto.Report{State: proto.Failed, Offset: off, Error: "storage"})
		return err
	}
	if _, e := os.Lstat(c.Config.Inbox); e != nil {
		return fail(e)
	}
	r, e := c.ReadReceipt(j.ID)
	saved := false
	if e == nil && r.Meta.Signature == j.Signature {
		if f, er := c.encrypted(j.ID); er == nil {
			hash, er := proto.HashReader(f)
			f.Close()
			saved = er == nil && hash == j.Hash
		}
	}
	if !saved {
		var existing int64
		if st, err := os.Stat(path); err == nil {
			existing = st.Size()
		}
		if free := proto.Available(c.Dir); free >= 0 && free < j.Bytes-existing+(16<<20) {
			return fail(errors.New("本机空间不足，无法暂存密文"))
		}
		if e = c.download(ctx, j, path); e != nil {
			var disk *diskError
			if errors.As(e, &disk) {
				return fail(e)
			}
			return e
		}
		if c.Paused() {
			return errPaused
		}
		if free := proto.Available(c.Config.Inbox); free >= 0 && free < j.Bytes+(16<<20) {
			return fail(errors.New("加密收件箱空间不足"))
		}
		if e = c.commitEncrypted(j, path); e != nil {
			return fail(e)
		}
		r = Receipt{ID: j.ID, From: j.From, Meta: j.Meta.Wire(), Saved: proto.Now(), Proof: j.SignReceipt(c.Config.ID, c.Config.Signing)}
		b, _ := json.Marshal(r)
		if e = proto.Atomic(c.receipt(j.ID), b); e != nil {
			return fail(e)
		}
	}
	if e = c.report(ctx, j, proto.Report{State: proto.Saved, Offset: j.Bytes, Proof: r.Proof}); e != nil {
		return e
	}
	_ = os.Remove(path)
	_ = os.Remove(c.localError(j.ID))
	return nil
}
func (c *Client) Archive() ([]LocalFile, error) {
	files, e := os.ReadDir(filepath.Join(c.Dir, "receipts"))
	if e != nil {
		return nil, e
	}
	out := []LocalFile{}
	for _, file := range files {
		id, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !proto.ValidID(id) {
			continue
		}
		r, e := c.ReadReceipt(id)
		if e != nil {
			return nil, e
		}
		j := r.job()
		if e = c.checkJob(&j, false); e != nil {
			return nil, e
		}
		out = append(out, LocalFile{ID: id, Name: j.Name, Sender: j.SenderName, From: j.From, Size: j.Size, Saved: r.Saved, Exported: r.Exported})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Saved > out[j].Saved })
	return out, nil
}
func (c *Client) ExportDir() string {
	if c.Config.Inbox == filepath.Join(c.Dir, "inbox") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Downloads", "SendDock-已解密")
	}
	return filepath.Join(filepath.Dir(c.Config.Inbox), "SendDock-已解密")
}
func (c *Client) Export(ctx context.Context, id, pass, base string) (string, error) {
	return c.export(ctx, id, base, func() ([]byte, error) {
		return vault.Open(c.Dir, pass, "将一份加密收件导出为可直接读取的明文文件", true)
	})
}

func (c *Client) ExportUnlocked(ctx context.Context, id, base string, access *vault.FileAccess) (string, error) {
	return c.export(ctx, id, base, func() ([]byte, error) {
		return access.OpenFiles(c.Dir, c.Config.ID)
	})
}

func (c *Client) export(ctx context.Context, id, base string, openFiles func() ([]byte, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !c.exportMu.TryLock() {
		return "", errors.New("另一项导出操作正在进行")
	}
	defer c.exportMu.Unlock()
	r, e := c.ReadReceipt(id)
	if e != nil {
		return "", e
	}
	j := r.job()
	if e = c.checkJob(&j, false); e != nil {
		return "", e
	}
	if j.Delivery(c.Config.ID) == nil {
		return "", errors.New("不是该文件的接收者")
	}
	f, e := c.encrypted(id)
	if e != nil {
		return "", e
	}
	defer f.Close()
	// Only this explicit path may open the file-key compartment.
	raw, e := openFiles()
	if e != nil {
		return "", e
	}
	defer clear(raw)
	identity, e := age.ParseHybridIdentity(string(raw))
	if e != nil || identity.Recipient().String() != c.Config.Member.PublicKey {
		return "", errors.New("文件密钥与接收设备不匹配")
	}
	if base == "" {
		base = c.ExportDir()
	}
	if base, e = filepath.Abs(base); e != nil {
		return "", e
	}
	if base == c.Config.Inbox || base == c.Dir {
		return "", errors.New("请选择独立的导出目录")
	}
	root, e := inboxDir(base, j.SenderName)
	if e != nil {
		return "", e
	}
	defer root.Close()
	if free := proto.Available(base); free >= 0 && free < j.Size+(16<<20) {
		return "", errors.New("导出目录空间不足")
	}
	rec, e := c.decrypt(ctx, j, f, root, identity)
	if e != nil {
		return "", e
	}
	r.Exported = proto.Now()
	b, _ := json.Marshal(r)
	out := filepath.Join(base, rec.Folder, rec.Filename)
	if e = proto.Atomic(c.receipt(id), b); e != nil {
		return out, errors.New("明文已导出，但本机状态未能更新")
	}
	c.signal()
	return out, nil
}
