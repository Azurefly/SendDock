package ui

import (
	"bytes"
	"context"
	"encoding/json"

	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"senddock/internal/client"
	"senddock/internal/hub"
	"senddock/internal/vault"
)

func TestDesktopBoundariesAndLock(t *testing.T) {
	const pass = "desktop-test-fixture-passphrase"
	base := t.TempDir()
	h, e := hub.Open(hub.Options{Dir: filepath.Join(base, "hub")})
	if e != nil {
		t.Fatal(e)
	}
	defer h.Close()
	server := httptest.NewServer(h.Handler())
	defer server.Close()
	inv, e := h.Invite(true)
	if e != nil {
		t.Fatal(e)
	}
	dir := filepath.Join(base, "client")
	c, e := client.PairDevice(t.Context(), client.PairOptions{Dir: dir, Inbox: filepath.Join(base, "in"), Name: "test-control", Server: server.URL, Code: inv.Code, Method: vault.Password, Pass: pass, Bootstrap: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	ctx, stop := context.WithCancel(t.Context())
	d := New(ctx, stop, dir, "", false)
	defer func() { stop(); d.Wait() }()
	const host = "127.0.0.1:35689"
	handler := d.Handler(host)
	call := func(path string, payload any, key, native, origin, authority string, code int) string {
		t.Helper()
		method := "GET"
		var b []byte
		if payload != nil {
			b, _ = json.Marshal(payload)
			method = "POST"
		}
		r := httptest.NewRequest(method, "http://"+host+"/api/"+path, bytes.NewReader(b))
		r.Host = authority
		r.Header.Set("X-SendDock", key)
		r.Header.Set("X-Native", native)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != code {
			t.Fatalf("%s got HTTP %d want %d: %.150s", path, rec.Code, code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatal("missing cache or frame protection")
		}
		text := rec.Body.String()
		for _, item := range []string{c.Config.Token, c.Config.MetaSecret, string(c.Config.Signing), pass, d.bridge, d.key} {
			if strings.Contains(text, item) {
				t.Fatal("private material in UI response")
			}
		}
		return text
	}
	normal := func(path string, payload any, code int) string {
		return call(path, payload, d.key, "", "http://"+host, host, code)
	}
	call("state", nil, "", "", "", host, 401)
	call("state", nil, d.key, "", "https://example.test", host, 403)
	call("state", nil, d.key, "", "", "example.test", 403)
	call("native", []string{vault.Path(dir)}, d.key, "", "", host, 403)
	call("native", []string{vault.Path(dir)}, d.key, d.bridge, "http://"+host, host, 403)
	call("native", []string{"../test"}, d.key, d.bridge, "", host, 400)
	if !strings.Contains(normal("bootstrap", nil, 200), `"locked":true`) {
		t.Fatal("must start locked")
	}
	normal("archive", nil, 423)
	normal("unlock", map[string]string{"pass": "incorrect password fixture"}, 403)
	normal("state", nil, 423)
	normal("unlock", map[string]string{"pass": pass}, 200)
	if !strings.Contains(normal("state", nil, 200), "test-control") {
		t.Fatal("owner identity not shown")
	}
	normal("archive", nil, 200)
	session, epoch := d.currentSession()
	if session == nil || session.access == nil || session.ctx.Err() != nil {
		t.Fatal("missing active desktop authorization")
	}
	// Another page opening the same process should not prompt again.
	normal("unlock", struct{}{}, 200)
	if same, _ := d.currentSession(); same != session {
		t.Fatal("second page replaced the local session")
	}
	normal("export", map[string]string{"id": "../x"}, 400)
	f := filepath.Join(base, "selected.txt")
	if e = os.WriteFile(f, []byte("test"), 0600); e != nil {
		t.Fatal(e)
	}
	call("native", []string{f}, "", d.bridge, "", host, 200)
	if strings.Contains(normal("state", nil, 200), f) {
		t.Fatal("native pick path leaked")
	}
	normal("lock", struct{}{}, 200)
	if session.ctx.Err() == nil {
		t.Fatal("lock did not cancel active session")
	}
	if _, err := session.access.OpenFiles(dir, c.Config.ID); err == nil {
		t.Fatal("locked session retained file access")
	}
	// Simulate an OS authentication completing after a newer lock request.
	profile, stale, err := vault.Unlock(dir, pass, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	clear(profile)
	if d.activate(ctx, epoch, c, false, stale) {
		t.Fatal("stale unlock reopened the desk")
	}
	if _, err := stale.OpenFiles(dir, c.Config.ID); err == nil {
		t.Fatal("stale access not destroyed")
	}
	for _, path := range []string{"invite", "send", "export", "action"} {
		normal(path, struct{}{}, 423)
	}
	normal("archive", nil, 423)
	normal("state", nil, 423)
	normal("unlock", map[string]string{"pass": "bad fixture passphrase"}, 403)
	normal("state", nil, 423)
	normal("unlock", map[string]string{"pass": pass}, 200)
	normal("state", nil, 200)
	active, _ := d.currentSession()
	if active == nil || active == session {
		t.Fatal("missing fresh session after lock")
	}
	normal("quit", struct{}{}, 200)
	normal("state", nil, 423)
	if _, err := active.access.OpenFiles(dir, c.Config.ID); err == nil {
		t.Fatal("quit retained file access")
	}
}
