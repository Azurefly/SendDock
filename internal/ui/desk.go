// Package ui serves a private desktop on a random loopback port. The NAS
// credential and age identity are never returned to the web frontend.
package ui

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"senddock/internal/client"
	"senddock/internal/proto"
	"senddock/internal/vault"
	"strings"
	"sync"
	"time"
)

//go:embed all:static
var assets embed.FS

type Pick struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Folder bool   `json:"folder"`
	path   string
}
type Desk struct {
	ctx       context.Context
	stop      context.CancelFunc
	Dir       string
	Inbox     string
	Demo      bool
	Host      string
	key       string
	bridge    string
	mu        sync.RWMutex
	gate      sync.Mutex
	migration migrationTask
	sessionMu sync.Mutex
	epoch     uint64
	session   *desktopSession
	clients   []*client.Client
	picks     []Pick
	wg        sync.WaitGroup
}
type desktopSession struct {
	ctx    context.Context
	cancel context.CancelFunc
	access *vault.FileAccess
}

type Bridge struct {
	Host   string `json:"host"`
	Key    string `json:"key"`
	Native string `json:"native"`
}

func (b Bridge) URL() string { return "http://" + b.Host + "/#" + b.Key }
func (d *Desk) Info() Bridge { return Bridge{d.Host, d.key, d.bridge} }
func New(ctx context.Context, stop context.CancelFunc, dir, inbox string, demo bool, clients ...*client.Client) *Desk {
	if inbox == "" {
		inbox = client.DefaultInbox()
	}
	d := &Desk{ctx: ctx, stop: stop, Dir: dir, Inbox: inbox, Demo: demo, key: proto.Token(), bridge: proto.Token()}
	if demo {
		run, cancel := context.WithCancel(ctx)
		d.session = &desktopSession{ctx: run, cancel: cancel}
	}
	for _, c := range clients {
		d.start(c)
	}
	return d
}
func (d *Desk) start(c *client.Client) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.clients = append(d.clients, c)
	d.wg.Add(1)
	go func() { defer d.wg.Done(); defer c.Close(); c.Run(d.ctx) }()
}
func (d *Desk) Wait() { d.lock(); d.wg.Wait() }
func (d *Desk) current(r *http.Request) *client.Client {
	d.mu.RLock()
	defer d.mu.RUnlock()
	view := r.Header.Get("X-View")
	for _, c := range d.clients {
		if !d.Demo || view == "" || view == c.Config.ID {
			return c
		}
	}
	return nil
}

func equal(a, b string) bool { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func write(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}
func fail(w http.ResponseWriter, code int, e error) {
	if status := client.Status(e); status >= 400 && status < 600 {
		code = status
	}
	write(w, code, map[string]string{"error": proto.Check(e).Error()})
}
func result(w http.ResponseWriter, out any, e error) {
	if e != nil {
		fail(w, 400, e)
	} else {
		write(w, 200, out)
	}
}
func decode(r *http.Request, out any) error {
	b, e := io.ReadAll(io.LimitReader(r.Body, 32769))
	if e != nil || len(b) > 32768 || json.Unmarshal(b, out) != nil {
		return errors.New("请求数据不完整")
	}
	return nil
}
func (d *Desk) Handler(host string) http.Handler {
	d.Host = host
	files, _ := fs.Sub(assets, "static")
	fileHandler := http.FileServer(http.FS(files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; object-src 'none'")
		origin := r.Header.Get("Origin")
		if r.Host != host || origin != "" && origin != "http://"+host || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Forbidden", 403)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Method != "GET" && r.Method != "HEAD" {
				http.Error(w, "Method not allowed", 405)
				return
			}
			fileHandler.ServeHTTP(w, r)
			return
		}
		// Native selections have a separate secret. Page requests can only send
		// file bytes the browser supplied, or opaque, preselected native item IDs.
		if r.URL.Path == "/api/native" {
			if r.Method != "POST" || !equal(d.bridge, r.Header.Get("X-Native")) || origin != "" {
				http.Error(w, "Forbidden", 403)
				return
			}
			var paths []string
			if e := decode(r, &paths); e != nil {
				fail(w, 400, e)
				return
			}
			result(w, true, d.AddPicks(paths))
			return
		}
		if !equal(d.key, r.Header.Get("X-SendDock")) {
			fail(w, 401, errors.New("请通过本机 SendDock 启动器重新打开页面"))
			return
		}
		d.api(w, r)
	})
}

func (d *Desk) AddPicks(paths []string) error {
	var picks []Pick
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			return errors.New("请传入文件绝对路径")
		}
		st, e := os.Lstat(path)
		if e != nil {
			return e
		}
		if !st.Mode().IsRegular() && !st.IsDir() {
			return errors.New("只支持普通文件或文件夹")
		}
		picks = append(picks, Pick{ID: proto.ID(), Name: st.Name(), Folder: st.IsDir(), Size: st.Size(), path: path})
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.picks)+len(picks) > 200 {
		return errors.New("一次最多选择 200 项")
	}
	d.picks = append(d.picks, picks...)
	if len(picks) > 0 {
		for _, c := range d.clients {
			c.Notify()
		}
	}
	return nil
}
func (d *Desk) picksCopy() []Pick {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return append([]Pick{}, d.picks...)
}
func (d *Desk) dropPick(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, p := range d.picks {
		if p.ID == id {
			d.picks = append(d.picks[:i], d.picks[i+1:]...)
			return
		}
	}
}

func (d *Desk) api(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	method := r.Method + " " + r.URL.Path
	c := d.current(r)
	switch method {
	case "GET /api/bootstrap":
		mode, e := vault.Mode(d.Dir)
		exists := e == nil || c != nil
		if e != nil && !os.IsNotExist(e) {
			fail(w, 500, e)
			return
		}
		if !exists {
			if _, e := os.Lstat(filepath.Join(d.Dir, "device.json")); e == nil {
				fail(w, 409, errors.New("旧版配置请移到单独目录保护，新版不读取未加密的设备密钥"))
				return
			}
		}
		name, _ := os.Hostname()
		name = strings.TrimSuffix(name, ".local")
		if !proto.ValidName(name, 64) {
			name = runtime.GOOS
		}
		d.mu.RLock()
		views := []map[string]string{}
		if d.Demo {
			for _, cl := range d.clients {
				views = append(views, map[string]string{"id": cl.Config.ID, "name": cl.Config.Name})
			}
		}
		d.mu.RUnlock()
		write(w, 200, map[string]any{"paired": exists, "locked": exists && d.locked(), "method": mode, "system": vault.Supported(), "demo": d.Demo, "views": views, "suggested": name, "defaultServer": client.DefaultServer, "inbox": d.Inbox, "version": proto.Version})
		return
	case "POST /api/lock":
		d.lock()
		write(w, 200, true)
		return
	case "POST /api/unlock":
		if !d.gate.TryLock() {
			fail(w, 429, errors.New("请先完成当前验证"))
			return
		}
		defer d.gate.Unlock()
		session, epoch := d.currentSession()
		if session != nil {
			// Another window already unlocked this process.
			write(w, 200, true)
			return
		}
		var req struct{ Pass string }
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
		current := d.current(r)
		receiver, access, e := client.UnlockSession(d.Dir, req.Pass, current)
		req.Pass = ""
		if e != nil {
			fail(w, 403, e)
			return
		}
		if !d.activate(ctx, epoch, receiver, current == nil, access) {
			fail(w, 423, errors.New("本机已重新锁定，请再试一次"))
			return
		}
		write(w, 200, true)
		return
	case "POST /api/pair":
		if !d.gate.TryLock() {
			fail(w, 429, errors.New("请先完成当前验证"))
			return
		}
		defer d.gate.Unlock()
		_, epoch := d.currentSession()
		if d.current(r) != nil || d.Demo {
			fail(w, 409, errors.New("本机已配对"))
			return
		}
		var req struct{ Server, Private, Name, Code, Pass string }
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
		mode := vault.Password
		if vault.Supported() {
			mode = vault.Mac
		}
		v, e := client.PairDevice(ctx, client.PairOptions{Dir: d.Dir, Server: req.Server, Private: req.Private, Name: req.Name, Code: req.Code, Inbox: d.Inbox, Pass: req.Pass, Method: mode})
		if e != nil {
			fail(w, 400, e)
			return
		}
		// A completed pairing is durable even if the first OS prompt is
		// cancelled. On failure show the unlock screen, never pair again.
		_, access, e := client.UnlockSession(d.Dir, req.Pass, v)
		req.Pass = ""
		if e != nil {
			v.Close()
			write(w, 200, map[string]string{"notice": proto.Check(e).Error()})
			return
		}
		d.activate(ctx, epoch, v, true, access)
		write(w, 200, true)
		return
	case "POST /api/quit":
		d.lock()
		write(w, 200, true)
		d.stop()
		return
	}
	session, _ := d.currentSession()
	if session == nil {
		fail(w, 423, errors.New("本机已锁定，请重新验证"))
		return
	}
	if c == nil {
		fail(w, 400, errors.New("请先配对本机"))
		return
	}
	// Revoke interactive operations with the session, independently of
	// the encrypted outbox and background receiver.
	ctx, cancel := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(session.ctx, cancel)
	defer func() { stopCancel(); cancel() }()
	if session.ctx.Err() != nil {
		fail(w, 423, errors.New("本机已锁定"))
		return
	}
	if r.URL.Path == "/api/relay" || strings.HasPrefix(r.URL.Path, "/api/relay/") {
		d.relayAPI(ctx, w, r, c, session)
		return
	}
	switch method {
	case "POST /api/reapply":
		var req struct{ Code string }
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
		result(w, true, c.Reapply(ctx, req.Code))
	case "GET /api/archive":
		items, e := c.Archive()
		result(w, items, e)
	case "POST /api/export":
		var req struct{ ID string }
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
		if !d.gate.TryLock() {
			fail(w, 429, errors.New("请先完成当前验证"))
			return
		}
		defer d.gate.Unlock()
		if d.Demo {
			fail(w, 403, errors.New("体验环境不提供明文导出"))
			return
		}
		path, e := c.ExportUnlocked(ctx, req.ID, "", session.access)
		result(w, map[string]string{"path": path}, e)
	case "GET /api/state":
		s, e := c.State(ctx)
		if client.Status(e) == 401 && c.NeverApproved() {
			write(w, 200, map[string]any{"waiting": true, "invalid": true, "name": c.Config.Name})
			return
		}
		if client.Status(e) == 423 {
			write(w, 200, map[string]any{"waiting": true, "fingerprint": c.Config.Member.Fingerprint(), "name": c.Config.Name})
			return
		}
		if e != nil {
			fail(w, 502, e)
			return
		}
		items, e := c.Pending()
		if e != nil {
			fail(w, 500, e)
			return
		}
		last, msg := c.Health()
		write(w, 200, map[string]any{"snapshot": s, "exportDir": c.ExportDir(), "pending": items, "paused": c.Paused(), "inbox": c.Config.Inbox, "server": c.Route().Server, "private": c.Route().Private, "endpoint": c.Endpoint(), "moving": d.migration.status().Running, "revision": c.Revision(), "last": last, "workerError": msg, "picks": d.picksCopy()})
	case "GET /api/events":
		f, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "No stream", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			change := c.Changed()
			if _, e := fmt.Fprint(w, "data: refresh\n\n"); e != nil {
				return
			}
			f.Flush()
			select {
			case <-ctx.Done():
				return
			case <-d.ctx.Done():
				return
			case <-ticker.C:
			case <-change:
			}
		}
	case "POST /api/send":
		q := r.URL.Query()
		recipients := q["to"]
		s, e := c.State(ctx)
		if e != nil {
			fail(w, 502, e)
			return
		}
		var p client.Pending
		if q.Get("pick") != "" {
			id := q.Get("pick")
			e = errors.New("选择的文件已失效，请重新选择")
			for _, item := range d.picksCopy() {
				if item.ID == id {
					p, e = c.QueueFile(ctx, s, recipients, item.path)
					if e == nil {
						d.dropPick(id)
					}
					break
				}
			}
		} else if q.Get("sample") == "1" && d.Demo {
			sample := "这是一份通过 SendDock 本机体验发送的真实文件。\r\n发件设备：" + c.Config.Name + "\r\n发送时间：" + time.Now().Format(time.RFC3339) + "\r\n"
			p, e = c.Queue(ctx, s, recipients, "试收文件.txt", strings.NewReader(sample), int64(len(sample)))
		} else {
			p, e = c.Queue(ctx, s, recipients, q.Get("name"), r.Body, r.ContentLength)
		}
		result(w, p, e)
	case "POST /api/invite":
		inv, e := c.Invite(ctx)
		result(w, inv, e)
	case "POST /api/action":
		var req struct {
			Action, ID, Pass, Fingerprint string
			Paused                        bool
		}
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
		var e error
		switch req.Action {
		case "pause":
			e = c.Pause(req.Paused)
			if e == nil {
				_, e = c.Heartbeat(ctx)
			}
		case "forget":
			e = c.Discard(ctx, req.ID)
		case "unpick":
			d.dropPick(req.ID)
		case "wake":
			c.Wake()
		case "folder":
			e = OpenFolder(c, req.ID)
		case "approve", "revoke", "reject":
			if !d.gate.TryLock() {
				fail(w, 429, errors.New("另有验证操作正在执行"))
				return
			}
			defer d.gate.Unlock()
			if d.Demo || !c.Config.Member.Owner {
				fail(w, 403, errors.New("仅管理员可管理设备"))
				return
			}
			if req.Action != "reject" {
				e = c.Reauthenticate(req.Pass, "确认修改 SendDock 的可信设备名单")
			}
			if session.ctx.Err() != nil {
				fail(w, 423, errors.New("本机已锁定，未继续修改设备名单"))
				return
			}
			if e == nil {
				e = c.Admin(ctx, req.ID, req.Action, req.Fingerprint)
			}
		case "cancel", "retry":
			e = c.Action(ctx, req.ID, req.Action)
		default:
			e = errors.New("未知命令")
		}
		result(w, true, e)
	default:
		http.NotFound(w, r)
	}
}
func OpenFolder(c *client.Client, id string) error {
	path := c.Config.Inbox
	if id != "" {
		r, e := c.ReadReceipt(id)
		if e != nil {
			return e
		}
		if r.Exported == 0 {
			return errors.New("此文件尚未导出")
		}
		path = c.ExportDir()
		fi, e := os.Lstat(path)
		if e != nil {
			return e
		}
		if !fi.IsDir() {
			return errors.New("收件文件夹不可用")
		}
	}
	return Open(path)
}
func Open(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("/usr/bin/open", path)
	case "windows":
		if strings.HasPrefix(path, "http://127.0.0.1:") {
			cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", path)
		} else {
			cmd = exec.Command("explorer.exe", path)
		}
	default:
		cmd = exec.Command("xdg-open", path)
	}
	if e := cmd.Start(); e != nil {
		return e
	}
	go cmd.Wait()
	return nil
}

// Serve only on an OS-assigned loopback port, with an unguessable secret
// passed as a URL fragment. Save bridge information in the same private dir.
func (d *Desk) Serve(noOpen bool) error {
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return e
	}
	defer l.Close()
	srv := http.Server{Handler: d.Handler(l.Addr().String()), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16384}
	b, _ := json.Marshal(d.Info())
	p := filepath.Join(d.Dir, "desk.json")
	if e = proto.Atomic(p, b); e != nil {
		return e
	}
	defer os.Remove(p)
	if noOpen {
		fmt.Printf("SendDock 已启动。本机入口（请勿分享）\n%s\n", d.Info().URL())
	}
	if !noOpen {
		if e = Open(d.Info().URL()); e != nil {
			fmt.Fprintln(os.Stderr, "浏览器未自动打开，请执行 senddock desk --no-open 查询本机入口。")
		}
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-d.ctx.Done()
		d.lock()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
	}()
	e = srv.Serve(l)
	if errors.Is(e, http.ErrServerClosed) {
		// Let cancelled exports close and remove temporary files before exit.
		<-drained
		return nil
	}
	return e
}

// No browser event, elapsed time or keepalive determines authorization.
// A successful local unlock lasts for this desk process until an explicit
// lock or quit. Epoch prevents an old OS prompt from undoing a newer lock.
func (d *Desk) currentSession() (*desktopSession, uint64) {
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	if d.ctx.Err() != nil {
		return nil, d.epoch
	}
	return d.session, d.epoch
}
func (d *Desk) locked() bool {
	s, _ := d.currentSession()
	return s == nil
}
func (d *Desk) activate(ctx context.Context, epoch uint64, c *client.Client, start bool, access *vault.FileAccess) bool {
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	if d.session != nil || d.epoch != epoch || d.ctx.Err() != nil || ctx.Err() != nil || access == nil {
		access.Close()
		if start {
			c.Close()
		}
		return false
	}
	if start {
		d.start(c)
	}
	run, cancel := context.WithCancel(d.ctx)
	d.session = &desktopSession{ctx: run, cancel: cancel, access: access}
	return true
}
func (d *Desk) lock() {
	d.sessionMu.Lock()
	defer d.sessionMu.Unlock()
	d.epoch++
	if s := d.session; s != nil {
		d.session = nil
		s.cancel()
		s.access.Close()
	}
}
