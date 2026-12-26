package client_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"senddock/internal/client"
	"senddock/internal/hub"
	"senddock/internal/proto"
)

type destination struct {
	h      *hub.Hub
	cfg    hub.Options
	t      *testing.T
	srv    *httptest.Server
	code   string
	guard  sync.RWMutex
	filter func(http.ResponseWriter, *http.Request, http.Handler)
}

func newDestination(t *testing.T, quota int64, filter func(http.ResponseWriter, *http.Request, http.Handler)) *destination {
	d := &destination{t: t, cfg: hub.Options{Dir: filepath.Join(t.TempDir(), "destination"), Quota: quota}, filter: filter}
	d.restart()
	inv, err := d.h.Invite(true)
	must(t, err)
	d.code = inv.Code
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.guard.RLock()
		defer d.guard.RUnlock()
		handle := d.h.Handler()
		if d.filter != nil {
			d.filter(w, r, handle)
			return
		}
		handle.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { d.srv.Close(); d.h.Close() })
	return d
}
func (d *destination) restart() {
	d.guard.Lock()
	defer d.guard.Unlock()
	if d.h != nil {
		must(d.t, d.h.Close())
	}
	h, e := hub.Open(d.cfg)
	must(d.t, e)
	d.h = h
}
func (d *destination) check(c *client.Client) client.Probe {
	p, e := c.CheckRelay(d.t.Context(), d.srv.URL, "")
	must(d.t, e)
	return p
}

func TestMoveAndReversePreserveHistoryAndOfflineDelivery(t *testing.T) {
	f := setup(t)
	completed := f.send("already-received.txt", []byte("receipt preserved"), "办公 PC")
	must(t, f.b.Receive(f.ctx, completed))
	payload := make([]byte, proto.MoveChunk*2+973)
	_, err := rand.Read(payload)
	must(t, err)
	j := f.send("原始待收.pdf", payload, "办公 PC")
	dest := newDestination(t, 100<<20, nil)
	p := dest.check(f.a)
	if p.Kind != "empty" || !p.SetupAvailable {
		t.Fatalf("unexpected candidate: %s", p.Kind)
	}
	must(t, f.a.SaveCandidate("备用机", p, false))
	if err = f.b.Migrate(f.ctx, p.Relay, dest.code, nil); err == nil {
		t.Fatal("nonowner moved group")
	}
	if err = f.a.Migrate(f.ctx, p.Relay, "INVALID", nil); err == nil {
		t.Fatal("wrong server code adopted")
	}
	var phases []string
	must(t, f.a.Migrate(f.ctx, p.Relay, dest.code, func(p client.MoveProgress) { phases = append(phases, p.Phase) }))
	if phases[len(phases)-1] != "done" || f.a.Revision() != 1 || f.a.Endpoint() != dest.srv.URL {
		t.Fatalf("did not commit: %v", phases)
	}
	first := f.a.Ticket()
	if first == "" || strings.Contains(first, f.a.Config.Token) {
		t.Fatal("invalid ticket")
	}
	if f.b.Revision() != 0 || f.c.Revision() != 0 {
		t.Fatal("offline client unexpectedly moved")
	}
	f.reboot()
	dest.restart()
	s := state(t, f.b)
	if f.b.Revision() != 1 || len(s.Jobs) != 2 || s.Jobs[0].ID != j.ID || s.Jobs[1].Stage != proto.Completed || s.Jobs[0].Name != "原始待收.pdf" {
		t.Fatal("restored state incorrect")
	}
	must(t, f.b.Receive(f.ctx, s.Jobs[0]))
	clearPath, e := f.b.Export(f.ctx, j.ID, testPass, "")
	must(t, e)
	data, e := os.ReadFile(clearPath)
	must(t, e)
	if !bytes.Equal(payload, data) {
		t.Fatal("migrated ciphertext decrypted incorrectly")
	}
	restored, e := client.LoadWith(f.a.Dir, testPass)
	must(t, e)
	defer restored.Close()
	list, e := restored.Candidates()
	must(t, e)
	if restored.Endpoint() != dest.srv.URL || len(list) != 1 || list[0].Relay != p.Relay {
		t.Fatal("local address or candidate not restored")
	}
	for _, n := range []string{"relay-list.age", "relay-route.age"} {
		raw, e := os.ReadFile(filepath.Join(f.a.Dir, n))
		must(t, e)
		if bytes.Contains(raw, []byte(dest.srv.URL)) || bytes.Contains(raw, []byte(dest.code)) {
			t.Fatal("address or setup code persisted in clear")
		}
	}
	// The third device can recover without ever contacting the old endpoint.
	must(t, f.c.ApplyTicket(f.ctx, first))
	old, e := f.a.CheckRelay(f.ctx, f.srv.URL, "")
	must(t, e)
	if old.Kind != "retired" {
		t.Fatal("previous server remained active")
	}
	later := f.send("切换后新增.txt", []byte("after switch"), "Linux")
	must(t, f.a.Migrate(f.ctx, old.Relay, "", nil))
	if f.a.Revision() != 2 || f.a.Endpoint() != f.srv.URL {
		t.Fatal("did not return with a higher revision")
	}
	dest.restart()
	f.reboot()
	s = state(t, f.c)
	if f.c.Endpoint() != f.srv.URL || len(s.Jobs) != 3 || s.Jobs[0].ID != later.ID || s.Jobs[1].Stage != proto.Completed {
		t.Fatal("reverse lost new file or receipt")
	}
	must(t, f.c.Receive(f.ctx, s.Jobs[0]))
	if e = f.c.ApplyTicket(f.ctx, first); e == nil {
		t.Fatal("accepted a stale ticket")
	}
	if f.c.Revision() != 2 {
		t.Fatal("stale ticket downgraded current relay")
	}
	if state(t, f.b).Jobs[0].Stage != proto.Completed || f.b.Revision() != 2 {
		t.Fatal("not all devices followed rollback")
	}
	if e = f.a.ApplyTicket(f.ctx, first+"x"); e == nil {
		t.Fatal("tampered ticket accepted")
	}
}

func TestMigrationCancellationAndCapacity(t *testing.T) {
	f := setup(t)
	j := f.send("机密.txt", bytes.Repeat([]byte("x"), 2*proto.MoveChunk), "办公 PC")
	tiny := newDestination(t, 1024, nil)
	p := tiny.check(f.a)
	if e := f.a.Migrate(f.ctx, p.Relay, tiny.code, nil); e == nil {
		t.Fatal("accepted undersized target")
	}
	if v := f.a.Overview(f.ctx); v.Info == nil || v.Info.Frozen != nil || v.Info.Forward != nil {
		t.Fatal("did not resume original")
	}
	dest := newDestination(t, 100<<20, nil)
	p = dest.check(f.a)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	var held bool
	e := f.a.Migrate(ctx, p.Relay, dest.code, func(progress client.MoveProgress) {
		if progress.Phase == "copying" && progress.Bytes > 0 && !held {
			held = true
			if _, err := f.b.Heartbeat(f.ctx); client.Status(err) != 503 {
				t.Errorf("writes not held: %v", err)
			}
			cancel()
		}
	})
	if !held || e == nil {
		t.Fatal("move not canceled")
	}
	if dest.check(f.a).Kind != "empty" {
		t.Fatal("target left reserved")
	}
	if f.a.Revision() != 0 || state(t, f.b).Jobs[0].ID != j.ID {
		t.Fatal("source changed on cancellation")
	}
	must(t, f.b.Receive(f.ctx, j))
}

func TestMigrationResumesInterruptedUpload(t *testing.T) {
	f := setup(t)
	b := make([]byte, proto.Chunk+100)
	_, e := rand.Read(b)
	must(t, e)
	p := f.queue("resume.bin", b, "Linux")
	f.interruptUpload.Store(true)
	if _, e = f.a.Upload(f.ctx, p); client.Status(e) != 503 {
		t.Fatalf("unexpected error %v", e)
	}
	dest := newDestination(t, 100<<20, nil)
	must(t, f.a.Migrate(f.ctx, dest.check(f.a).Relay, dest.code, nil))
	if state(t, f.a).Jobs[0].Offset != proto.Chunk {
		t.Fatal("did not retain confirmed bytes")
	}
	j, e := f.a.Upload(f.ctx, p)
	must(t, e)
	state(t, f.c)
	must(t, f.c.Receive(f.ctx, j))
	if state(t, f.b).Jobs[0].Stage != proto.Completed {
		t.Fatal("did not resume delivery")
	}
}

func TestRelayAliasAndAnonymousProbes(t *testing.T) {
	f := setup(t)
	var leak atomic.Bool
	alias := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/move/probe/") && (r.Header.Get("Authorization") != "" || r.Header.Get("X-SD-Signature") != "") {
			leak.Store(true)
		}
		f.serve(w, r)
	}))
	defer alias.Close()
	p, e := f.a.CheckRelay(f.ctx, alias.URL, f.srv.URL)
	must(t, e)
	if leak.Load() {
		t.Fatal("sent credentials in probe")
	}
	other := newDestination(t, 100<<20, nil)
	if _, e = f.a.CheckRelay(f.ctx, alias.URL, other.srv.URL); e == nil {
		t.Fatal("mixed two servers")
	}
	must(t, f.a.Migrate(f.ctx, p.Relay, "", nil))
	state(t, f.b)
	if f.b.Route() != p.Relay || f.b.Revision() != 1 {
		t.Fatal("alias did not propagate")
	}
	must(t, f.a.Migrate(f.ctx, *f.a.Overview(f.ctx).Previous, "", nil))
	state(t, f.b)
	if f.b.Route().Server != f.srv.URL || f.b.Revision() != 2 {
		t.Fatal("alias rollback failed")
	}
}

func TestInterruptedHandoffAndNoBearerDuringImport(t *testing.T) {
	f := setup(t)
	var cut atomic.Bool
	dest := newDestination(t, 100<<20, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if strings.HasPrefix(r.URL.Path, "/v1/move/") && r.URL.Path != "/v1/move/status" && r.URL.Path != "/v1/move/ack" && r.Header.Get("Authorization") != "" {
			t.Error("source bearer used during claim/import")
		}
		if r.URL.Path == "/v1/move/activate" && cut.Load() {
			http.Error(w, "test interruption", 503)
			return
		}
		next.ServeHTTP(w, r)
	})
	p := dest.check(f.a)
	cut.Store(true)
	if err := f.a.Migrate(f.ctx, p.Relay, dest.code, nil); err == nil {
		t.Fatal("expected interrupted activation")
	}
	if dest.check(f.a).Kind != "receiving" {
		t.Fatal("durable ready marker missing")
	}
	f.reboot()
	dest.restart()
	cut.Store(false)
	state(t, f.b)
	if f.b.Revision() != 1 || f.b.Endpoint() != dest.srv.URL {
		t.Fatal("device could not carry commit after crash")
	}
	state(t, f.a)
}

func TestClearOnlyAnAlreadyCanceledBatchAfterOutage(t *testing.T) {
	f := setup(t)
	var offline atomic.Bool
	d := newDestination(t, 100<<20, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if r.URL.Path == "/v1/move/drop" && offline.Load() {
			http.Error(w, "offline", 503)
			return
		}
		next.ServeHTTP(w, r)
	})
	p := d.check(f.a)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	var batch string
	e := f.a.Migrate(ctx, p.Relay, d.code, func(progress client.MoveProgress) {
		if progress.Phase == "copying" && progress.Bytes == 0 {
			incoming := d.check(f.a)
			batch = incoming.Pending
			if !proto.ValidID(batch) {
				t.Fatal("missing batch")
			}
			if err := f.a.ClearCanceled(f.ctx, p.Relay, batch); client.Status(err) != 409 {
				t.Fatalf("live batch was cleared: %v", err)
			}
			if _, err := hub.LocalInvite(d.cfg.Dir, true); err == nil {
				t.Fatal("bootstrap must be disabled during a reservation")
			}
			offline.Store(true)
			cancel()
		}
	})
	if e == nil || batch == "" || d.check(f.a).Kind != "receiving" {
		t.Fatal("failed to simulate lost cancel acknowledgment")
	}
	offline.Store(false)
	// A later cancellation must not erase the earlier decision.
	other := newDestination(t, 100<<20, nil)
	ctx2, cancel2 := context.WithCancel(f.ctx)
	defer cancel2()
	if e = f.a.Migrate(ctx2, other.check(f.a).Relay, other.code, func(s client.MoveProgress) {
		if s.Phase == "copying" {
			cancel2()
		}
	}); e == nil {
		t.Fatal("expected a second abort")
	}
	f.reboot()
	d.restart()
	if e = f.b.ClearCanceled(f.ctx, p.Relay, batch); e == nil {
		t.Fatal("member cleared staging")
	}
	if e = f.a.ClearCanceled(f.ctx, p.Relay, proto.ID()); e == nil {
		t.Fatal("wrong batch cleared staging")
	}
	must(t, f.a.ClearCanceled(f.ctx, p.Relay, batch))
	if v := d.check(f.a); v.Kind != "empty" || !v.SetupAvailable {
		t.Fatal("target did not recover")
	}
	if e = f.a.Migrate(f.ctx, p.Relay, d.code, nil); e == nil {
		t.Fatal("single use setup code was reusable")
	}
	b, e := os.ReadFile(filepath.Join(d.cfg.Dir, "pair-code"))
	must(t, e)
	must(t, f.a.Migrate(f.ctx, p.Relay, strings.TrimSpace(string(b)), nil))
}

func TestAgentReloadsSignedRouteAndReportsOnlyConfirmedDevices(t *testing.T) {
	f := setup(t)
	d := newDestination(t, 100<<20, nil)
	must(t, f.a.Migrate(f.ctx, d.check(f.a).Relay, d.code, nil))
	info := f.a.Overview(f.ctx).Info
	if info == nil || info.Updated != 1 || len(info.Awaiting) != 2 {
		t.Fatalf("expected 1/3 confirmations")
	}
	cli, e := client.LoadWith(f.b.Dir, testPass)
	must(t, e)
	defer cli.Close()
	must(t, cli.ApplyTicket(f.ctx, f.a.Ticket()))
	f.srv.Close() // No redirect is possible from this point.
	if f.b.Revision() != 0 {
		t.Fatal("agent already updated")
	}
	if _, e = f.b.Heartbeat(f.ctx); e != nil {
		t.Fatal(e)
	}
	if f.b.Endpoint() != d.srv.URL || f.b.Revision() != 1 {
		t.Fatal("running process missed signed route")
	}
	info = f.a.Overview(f.ctx).Info
	if info == nil || info.Updated != 2 || len(info.Awaiting) != 1 || info.Awaiting[0] != "Linux" {
		t.Fatal("waiting list should use local device names")
	}
	b, e := os.ReadFile(filepath.Join(f.b.Dir, "relay-route.age"))
	must(t, e)
	b[len(b)/2] ^= 1
	must(t, proto.Atomic(filepath.Join(f.b.Dir, "relay-route.age"), b))
	if _, e = f.b.State(f.ctx); e == nil {
		t.Fatal("damaged route ignored")
	}
}

func TestPrivateAddressRecheckedBeforeFallback(t *testing.T) {
	f := setup(t)
	d := newDestination(t, 100<<20, nil)
	foreign := newDestination(t, 100<<20, nil)
	var replaced, leaked atomic.Bool
	alias := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if replaced.Load() {
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-SD-Signature") != "" {
				leaked.Store(true)
			}
			foreign.h.Handler().ServeHTTP(w, r)
			return
		}
		d.h.Handler().ServeHTTP(w, r)
	}))
	defer alias.Close()
	p, e := f.a.CheckRelay(f.ctx, d.srv.URL, alias.URL)
	must(t, e)
	must(t, f.a.Migrate(f.ctx, p.Relay, d.code, nil))
	replaced.Store(true)
	state(t, f.b)
	if f.b.Endpoint() != d.srv.URL || leaked.Load() {
		t.Fatal("untrusted private endpoint received credentials")
	}
	reloaded, e := client.LoadWith(f.b.Dir, testPass)
	must(t, e)
	defer reloaded.Close()
	state(t, reloaded)
	if reloaded.Endpoint() != d.srv.URL || leaked.Load() {
		t.Fatal("cached private endpoint used without verifying on restart")
	}
}

func TestCorruptCiphertextNeverBecomesActive(t *testing.T) {
	f := setup(t)
	j := f.send("校验文件", []byte("some confidential content"), "Linux")
	d := newDestination(t, 100<<20, nil)
	p := d.check(f.a)
	var wrote bool
	e := f.a.Migrate(f.ctx, p.Relay, d.code, func(s client.MoveProgress) {
		if s.Phase != "verifying" {
			return
		}
		name := filepath.Join(d.cfg.Dir, "move-"+d.check(f.a).Pending, j.ID+".age")
		data, err := os.ReadFile(name)
		must(t, err)
		data[len(data)/2] ^= 1
		must(t, os.WriteFile(name, data, 0600))
		wrote = true
	})
	if !wrote || client.Status(e) != 409 {
		t.Fatalf("corrupt copy accepted: %v", e)
	}
	if d.check(f.a).Kind != "empty" || f.a.Revision() != 0 {
		t.Fatal("unexpected active writer")
	}
	must(t, f.c.Receive(f.ctx, j))
}
