package client_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"senddock/internal/client"
	"senddock/internal/hub"
	"senddock/internal/proto"
)

const testPass = "only used by secure integration tests"

type fixture struct {
	t                                               *testing.T
	ctx                                             context.Context
	h                                               *hub.Hub
	handler                                         http.Handler
	srv                                             *httptest.Server
	cfg                                             hub.Options
	root                                            string
	a, b, c                                         *client.Client
	mu                                              sync.RWMutex
	interruptUpload, interruptDownload, lostReceipt atomic.Bool
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func (f *fixture) reboot() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.h != nil {
		must(f.t, f.h.Close())
	}
	h, e := hub.Open(f.cfg)
	must(f.t, e)
	f.h = h
	f.handler = h.Handler()
}
func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if r.Method == "PATCH" && r.Header.Get("Upload-Offset") != "0" && f.interruptUpload.CompareAndSwap(true, false) {
		http.Error(w, "power cut", 503)
		return
	}
	if r.Method == "GET" && strings.HasPrefix(r.Header.Get("Range"), "bytes=4194304-") && f.interruptDownload.CompareAndSwap(true, false) {
		http.Error(w, "connection lost", 503)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/report") && f.lostReceipt.Load() {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(b))
		var p proto.Report
		_ = json.Unmarshal(b, &p)
		if p.State == proto.Saved && f.lostReceipt.CompareAndSwap(true, false) {
			http.Error(w, "lost receipt", 503)
			return
		}
	}
	f.handler.ServeHTTP(w, r)
}
func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), ctx: t.Context()}
	f.cfg = hub.Options{Dir: filepath.Join(f.root, "hub"), Quota: 100 << 20}
	f.reboot()
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() { f.srv.Close(); f.h.Close() })
	admin, e := f.h.Invite(true)
	must(t, e)
	pair := func(name, code string, owner bool) *client.Client {
		opt := client.PairOptions{Dir: filepath.Join(f.root, name), Name: name, Server: f.srv.URL, Inbox: filepath.Join(f.root, "in", name), Method: "argon2id", Pass: testPass, Code: code, Bootstrap: owner}
		c, e := client.PairDevice(f.ctx, opt)
		must(t, e)
		t.Cleanup(c.Close)
		if !owner {
			if _, e = c.State(f.ctx); client.Status(e) != 423 {
				t.Fatalf("unapproved device was not locked: %v", e)
			}
			opt.Dir = filepath.Join(f.root, "reuse")
			_, e = client.PairDevice(f.ctx, opt)
			if client.Status(e) != 403 {
				t.Fatalf("reused invite permitted: %v", e)
			}
			s := state(t, f.a)
			if len(s.Approvals) != 1 || s.Approvals[0].Name != name || s.Approvals[0].Code != c.Config.Member.Fingerprint() {
				t.Fatalf("pending request missing: %#v", s.Approvals)
			}
			if f.a.Admin(f.ctx, c.Config.ID, "approve", "incorrect") == nil {
				t.Fatal("wrong fingerprint accepted")
			}
			must(t, f.a.Admin(f.ctx, c.Config.ID, "approve", s.Approvals[0].Code))
		}
		state(t, c)
		return c
	}
	f.a = pair("随身 Mac", admin.Code, true)
	inv, e := f.a.Invite(f.ctx)
	must(t, e)
	f.b = pair("办公 PC", inv.Code, false)
	inv, e = f.a.Invite(f.ctx)
	must(t, e)
	f.c = pair("Linux", inv.Code, false)
	state(t, f.b)
	return f
}
func state(t *testing.T, c *client.Client) proto.Snapshot {
	t.Helper()
	v, e := c.State(t.Context())
	must(t, e)
	return v
}
func (f *fixture) queue(name string, content []byte, to ...string) client.Pending {
	f.t.Helper()
	p, e := f.a.Queue(f.ctx, state(f.t, f.a), to, name, bytes.NewReader(content), int64(len(content)))
	must(f.t, e)
	return p
}
func (f *fixture) send(name string, b []byte, to ...string) proto.Job {
	f.t.Helper()
	j, e := f.a.Upload(f.ctx, f.queue(name, b, to...))
	must(f.t, e)
	return j
}
func TestEndToEndOfflineResumeAndAck(t *testing.T) {
	f := setup(t)
	b := make([]byte, 2*proto.Chunk+123)
	_, e := rand.Read(b)
	must(t, e)
	p := f.queue("项目.zip", b, "办公 PC")
	f.interruptUpload.Store(true)
	_, e = f.a.Upload(f.ctx, p)
	if client.Status(e) != 503 {
		t.Fatalf("expected simulated outage: %v", e)
	}
	s := state(t, f.c)
	if len(s.Jobs) != 1 || s.Jobs[0].Stage != proto.Uploading || s.Jobs[0].Offset != proto.Chunk || s.Jobs[0].StoredAt != 0 {
		t.Fatalf("invalid interrupted upload: %+v", s.Jobs)
	}
	f.reboot()
	sender, e := client.LoadWith(f.a.Dir, testPass)
	must(t, e)
	queue, e := sender.Pending()
	must(t, e)
	if len(queue) != 1 {
		t.Fatal("missing queue on restart")
	}
	j, e := sender.Upload(f.ctx, queue[0])
	must(t, e)
	sender.Close()
	f.a.Close()
	if j.Stage != proto.Stored || j.StoredAt <= 0 || j.Bytes == j.Size {
		t.Fatalf("invalid commit: %+v", j)
	}
	if q, _ := sender.Pending(); len(q) != 0 {
		t.Fatal("saved item retained in sender queue")
	}
	path := filepath.Join(f.cfg.Dir, "blobs", j.ID+".age")
	cipher, e := os.ReadFile(path)
	must(t, e)
	if bytes.Contains(cipher, b[:64]) || !bytes.HasPrefix(cipher, []byte("age-encryption.org/v1")) {
		t.Fatal("plaintext on NAS")
	}
	var out proto.Job
	err := f.c.JSON(f.ctx, "GET", "/v1/jobs/"+j.ID+"/content", nil, &out)
	if client.Status(err) != 403 {
		t.Fatalf("observer downloaded blob: %v", err)
	}
	err = f.c.JSON(f.ctx, "POST", "/v1/jobs/"+j.ID+"/report", proto.Report{State: "saved", Offset: j.Bytes, Location: "bad"}, nil)
	if client.Status(err) != 403 {
		t.Fatalf("observer forged ACK: %v", err)
	}
	must(t, f.b.Pause(true))
	w, e := f.b.Heartbeat(f.ctx)
	must(t, e)
	if len(w) != 0 {
		t.Fatal("paused endpoint received")
	}
	must(t, f.b.Pause(false))
	f.interruptDownload.Store(true)
	e = f.b.Receive(f.ctx, j)
	if client.Status(e) != 503 {
		t.Fatalf("interrupted download %v", e)
	}
	if state(t, f.c).Jobs[0].Deliveries[0].Offset != proto.Chunk {
		t.Fatal("download progress not observed")
	}
	f.reboot()
	receiver, e := client.LoadWith(f.b.Dir, testPass)
	must(t, e)
	defer receiver.Close()
	w, e = receiver.Heartbeat(f.ctx)
	must(t, e)
	if len(w) != 1 {
		t.Fatal("missing incoming file")
	}
	f.lostReceipt.Store(true)
	e = receiver.Receive(f.ctx, w[0])
	if client.Status(e) != 503 {
		t.Fatalf("simulated lost ACK %v", e)
	}
	if state(t, f.c).Jobs[0].Stage != proto.Stored {
		t.Fatal("server confused 100% download with ACK")
	}
	if _, e = os.Stat(path); e != nil {
		t.Fatal("deleted before ACK")
	}
	must(t, receiver.Receive(f.ctx, w[0]))
	s = state(t, f.c)
	if s.Jobs[0].Stage != proto.Completed || s.Used != 0 || s.Jobs[0].Deliveries[0].State != proto.Saved {
		t.Fatalf("missing delivery: %+v", s)
	}
	if _, e = os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("not released")
	}
	if f, err := os.ReadFile(filepath.Join(receiver.Config.Inbox, j.ID+".age")); err != nil || !bytes.Equal(f, cipher) {
		t.Fatal("inbox is not original ciphertext")
	}
	if _, err := os.Stat(receiver.ExportDir()); !os.IsNotExist(err) {
		t.Fatal("exported plaintext before explicit unlock")
	}
	if _, err := receiver.Export(f.ctx, j.ID, "incorrect passphrase for test", ""); err == nil {
		t.Fatal("wrong passphrase exported file")
	}
	if _, err := os.Stat(receiver.ExportDir()); !os.IsNotExist(err) {
		t.Fatal("failed unlock created output")
	}
	_, e = receiver.Export(f.ctx, j.ID, testPass, "")
	must(t, e)
	dir := filepath.Join(receiver.ExportDir(), "随身 Mac")
	entries, e := os.ReadDir(dir)
	must(t, e)
	if len(entries) != 1 {
		t.Fatalf("ACK retry produced %d copies", len(entries))
	}
	got, e := os.ReadFile(filepath.Join(dir, "项目.zip"))
	must(t, e)
	if !bytes.Equal(got, b) {
		t.Fatal("output differs")
	}
	t.Logf("resumed both directions across hub restarts, observer verified %d plaintext bytes, no duplicate after lost ACK", len(got))
}
func TestManyRecipientsAndNoClobber(t *testing.T) {
	f := setup(t)
	for i, content := range []string{"first", "", "third"} {
		j := f.send("资料.txt", []byte(content), "办公 PC", "Linux")
		must(t, f.b.Receive(f.ctx, j))
		s := state(t, f.a)
		if s.Used != j.Bytes || s.Jobs[0].Stage != proto.Stored {
			t.Fatal("multi-target file freed too early")
		}
		must(t, f.c.Receive(f.ctx, j))
		if state(t, f.b).Used != 0 {
			t.Fatal("quota not reclaimed")
		}
		_, e := f.b.Export(f.ctx, j.ID, testPass, "")
		must(t, e)
		n := "资料.txt"
		if i > 0 {
			n = fmt.Sprintf("资料 (%d).txt", i+1)
		}
		data, e := os.ReadFile(filepath.Join(f.b.ExportDir(), "随身 Mac", n))
		must(t, e)
		if string(data) != content {
			t.Fatal("wrong data")
		}
	}
	data, e := os.ReadFile(filepath.Join(f.b.ExportDir(), "随身 Mac", "资料.txt"))
	must(t, e)
	if string(data) != "first" {
		t.Fatal("overwrote existing file")
	}
}
func TestCancelRevokeExpiryAndPermissions(t *testing.T) {
	f := setup(t)
	_, e := f.b.Invite(f.ctx)
	if client.Status(e) != 403 {
		t.Fatal("member invited new user")
	}
	j := f.send("one.bin", []byte{0, 1}, "办公 PC")
	if client.Status(f.c.Action(f.ctx, j.ID, "cancel")) != 403 {
		t.Fatal("observer canceled another person's file")
	}
	must(t, f.a.Action(f.ctx, j.ID, "cancel"))
	if state(t, f.a).Used != 0 {
		t.Fatal("cancellation did not free quota")
	}
	j = f.send("another.txt", nil, "办公 PC", "Linux")
	must(t, f.a.Action(f.ctx, f.b.Config.ID, "revoke"))
	if _, e = f.b.State(f.ctx); client.Status(e) != 401 {
		t.Fatal("removed device still authorized")
	}
	must(t, f.c.Receive(f.ctx, j))
	if state(t, f.a).Used != 0 {
		t.Fatal("revoked recipient held quota")
	}
	f.cfg.Retention = time.Second
	f.reboot()
	j = f.send("expires.txt", nil, "Linux")
	time.Sleep(time.Until(time.UnixMilli(j.Expires + 1)))
	must(t, f.h.Cleanup())
	s := state(t, f.a)
	if s.Used != 0 || s.Jobs[0].Stage != proto.Expired {
		t.Fatal("expiry failed")
	}
}
func TestTamperAndRetry(t *testing.T) {
	f := setup(t)
	j := f.send("example.dat", []byte("1234"), "办公 PC")
	path := filepath.Join(f.cfg.Dir, "blobs", j.ID+".age")
	correct, e := os.ReadFile(path)
	must(t, e)
	corrupt := append([]byte{}, correct...)
	corrupt[len(corrupt)-1] ^= 1
	must(t, os.WriteFile(path, corrupt, 0600))
	if e = f.b.Receive(f.ctx, j); e == nil {
		t.Fatal("accepted corrupt file")
	}
	s := state(t, f.c)
	if s.Jobs[0].Deliveries[0].State != proto.Failed {
		t.Fatal("failure not reported")
	}
	must(t, os.WriteFile(path, correct, 0600))
	must(t, f.a.Action(f.ctx, j.ID, "retry"))
	must(t, f.b.Receive(f.ctx, state(t, f.b).Jobs[0]))
}
func TestInputAndSymlinkSafety(t *testing.T) {
	f := setup(t)
	s := state(t, f.a)
	for _, name := range []string{"../test", "CON", "nul.txt", "C:\\test", "a:b", " a", ".secret", "name\n", "foo\u202etxt"} {
		_, e := f.a.Queue(f.ctx, s, []string{"Linux"}, name, bytes.NewReader(nil), 0)
		if e == nil {
			t.Errorf("accepted %q", name)
		}
	}
	if _, e := f.a.QueueFile(f.ctx, s, []string{"Linux"}, f.a.Dir); e == nil {
		t.Fatal("sent private state folder")
	}
	if _, e := client.PairDevice(f.ctx, client.PairOptions{Dir: t.TempDir(), Server: "http://example.com", Name: "PC", Code: "fake"}); e == nil {
		t.Fatal("permitted plain HTTP for public endpoint")
	}
	must(t, os.MkdirAll(f.b.ExportDir(), 0700))
	if e := os.Symlink(f.root, filepath.Join(f.b.ExportDir(), "随身 Mac")); e != nil {
		t.Skip(e)
	}
	j := f.send("outside.txt", nil, "办公 PC")
	must(t, f.b.Receive(f.ctx, j))
	if _, e := f.b.Export(f.ctx, j.ID, testPass, ""); e == nil {
		t.Fatal("accepted symlink")
	}
	if _, e := os.Stat(filepath.Join(f.root, "outside.txt")); !os.IsNotExist(e) {
		t.Fatal("escaped inbox")
	}
}
