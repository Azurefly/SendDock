package client_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"senddock/internal/client"
	"senddock/internal/proto"
)

func TestNoPlaintextAtRestAndPrivateNames(t *testing.T) {
	f := setup(t)
	secret := []byte("never-persist-this-cleartext-8f92f2f33b")
	const name = "private-合同-51eab7f3.pdf"
	p := f.queue(name, secret, "办公 PC")
	check := func(dir string) {
		t.Helper()
		e := filepath.WalkDir(dir, func(path string, item os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if item.IsDir() {
				return nil
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			for _, s := range []string{string(secret), name, "随身 Mac", "办公 PC", testPass, f.a.Config.Token, f.b.Config.Token, f.a.Config.MetaSecret, "AGE-SECRET-KEY-"} {
				if bytes.Contains(b, []byte(s)) || strings.Contains(item.Name(), s) {
					t.Fatalf("sensitive value persisted in %s", item.Name())
				}
			}
			return nil
		})
		must(t, e)
	}
	check(f.a.Dir)
	j, e := f.a.Upload(f.ctx, p)
	must(t, e)
	check(f.cfg.Dir)
	if state(t, f.a).Jobs[0].Name != name || state(t, f.b).Jobs[0].Name != name || state(t, f.c).Jobs[0].Name == name {
		t.Fatal("file name visibility is incorrect")
	}
	if _, e := os.Stat(f.b.ExportDir()); !os.IsNotExist(e) {
		t.Fatal("cleartext folder exists before unlock")
	}
	must(t, f.b.Receive(f.ctx, j))
	for _, p := range []string{f.cfg.Dir, f.b.Dir, f.b.Config.Inbox} {
		check(p)
	}
	receipt, e := f.b.ReadReceipt(j.ID)
	must(t, e)
	if receipt.Meta.Name != proto.OpaqueName {
		t.Fatal("receipt leaked name")
	}
	local, e := f.b.Archive()
	must(t, e)
	if len(local) != 1 || local[0].Name != name || local[0].Exported != 0 {
		t.Fatal("archive state")
	}
	_, e = f.c.Export(f.ctx, j.ID, testPass, "")
	if e == nil {
		t.Fatal("third device allowed to export")
	}
	restored, e := client.LoadWith(f.b.Dir, testPass)
	must(t, e)
	defer restored.Close()
	path, e := restored.Export(f.ctx, j.ID, testPass, "")
	must(t, e)
	b, e := os.ReadFile(path)
	must(t, e)
	if !bytes.Equal(b, secret) {
		t.Fatal("plaintext changed")
	}
	check(f.cfg.Dir)
}
func TestUntrustedRelayCannotReplaceKeysOrForgeSender(t *testing.T) {
	f := setup(t)
	j := f.send("文件.txt", []byte("sample"), "办公 PC")
	s := state(t, f.a)
	s.Device(f.b.Config.ID).PublicKey = f.c.Config.Member.PublicKey
	if _, e := f.a.Queue(f.ctx, s, []string{"办公 PC"}, "bad.txt", strings.NewReader("no"), 2); e == nil {
		t.Fatal("accepted swapped recipient key")
	}
	j.From = f.c.Config.ID
	if e := f.b.Receive(f.ctx, j); e == nil {
		t.Fatal("accepted spoofed sender")
	}
	j.From = f.a.Config.ID
	j.Sealed[12] ^= 1
	if e := f.b.Receive(f.ctx, j); e == nil {
		t.Fatal("accepted changed manifest")
	}
	// An authenticated recipient still has to actually sign the receipt.
	if e := f.b.JSON(f.ctx, "POST", "/v1/jobs/"+j.ID+"/report", proto.Report{State: proto.Saved, Offset: j.Bytes, Proof: "unverified"}, nil); client.Status(e) != 400 {
		t.Fatalf("accepted fake receipt: %v", e)
	}
	if state(t, f.c).Used == 0 {
		t.Fatal("prematurely released ciphertext")
	}
	// Copy a perfectly valid public directory and modify just its version.
	b, e := os.ReadFile(filepath.Join(f.a.Dir, "directory.signed"))
	must(t, e)
	var d proto.Directory
	must(t, json.Unmarshal(b, &d))
	if e = d.Validate(f.a.Config.Root); e != nil {
		t.Fatal(e)
	}
	d.Version++
	if d.Validate(f.a.Config.Root) == nil {
		t.Fatal("modified directory accepted")
	}
}
func TestRequestRequiresProofAndRejectsReplay(t *testing.T) {
	f := setup(t)
	req := httptest.NewRequest("GET", "/v1/state", nil)
	req.Header.Set("Authorization", "Bearer "+f.a.Config.Token)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("token alone authorized access (%d)", rec.Code)
	}
	original := f.handler
	var captured *http.Request
	f.mu.Lock()
	f.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/state" {
			captured = r.Clone(f.ctx)
		}
		original.ServeHTTP(w, r)
	})
	f.mu.Unlock()
	state(t, f.a)
	f.mu.Lock()
	defer f.mu.Unlock()
	if captured == nil {
		t.Fatal("missing capture")
	}
	rec = httptest.NewRecorder()
	original.ServeHTTP(rec, captured)
	if rec.Code != 409 {
		t.Fatalf("replayed request accepted (%d)", rec.Code)
	}
}
func TestNoPinFallbackOrForgedOffer(t *testing.T) {
	f := setup(t)
	inv, e := f.a.Invite(f.ctx)
	must(t, e)
	var offer proto.Offer
	must(t, f.a.JSON(f.ctx, "POST", "/v1/offer", proto.Offer{Ref: proto.OfferRef(inv.Code)}, &offer))
	if !offer.Authentic(inv.Code) {
		t.Fatal("valid invitation rejected")
	}
	offer.Authority.PublicKey = f.b.Config.Member.PublicKey
	if offer.Authentic(inv.Code) {
		t.Fatal("accepted changed authority")
	}
	if offer.Authentic("wrong invitation") {
		t.Fatal("wrong invitation accepted")
	}
	if _, e := client.LoadWith(f.a.Dir, "bad phrase with enough characters"); e == nil {
		t.Fatal("wrong device unlock succeeded")
	}
}
func TestRevokeQueuedSenderAndInertExport(t *testing.T) {
	f := setup(t)
	file, e := f.b.Queue(f.ctx, state(t, f.b), []string{"Linux"}, "wait.txt", strings.NewReader("hello"), 5)
	must(t, e)
	_, e = f.b.Upload(f.ctx, file)
	must(t, e)
	must(t, f.a.Action(f.ctx, f.b.Config.ID, "revoke"))
	if s := state(t, f.c); s.Used != 0 || s.Jobs[0].Stage != proto.Canceled {
		t.Fatal("revoked sender left a deliverable item")
	}
	j := f.send("shortcut.lnk", []byte("not an executable"), "Linux")
	must(t, f.c.Receive(f.ctx, j))
	path, e := f.c.Export(f.ctx, j.ID, testPass, "")
	must(t, e)
	if !strings.HasSuffix(path, ".lnk.download") {
		t.Fatal("shortcut left active")
	}
}
func TestDeclinedEnrollmentCanReapply(t *testing.T) {
	f := setup(t)
	invite, e := f.a.Invite(f.ctx)
	must(t, e)
	d, e := client.PairDevice(f.ctx, client.PairOptions{Dir: filepath.Join(f.root, "fourth"), Server: f.srv.URL, Inbox: filepath.Join(f.root, "fourth-in"), Name: "device-4", Code: invite.Code, Pass: testPass, Method: "argon2id"})
	must(t, e)
	defer d.Close()
	must(t, f.a.Admin(f.ctx, d.Config.ID, "reject", ""))
	if _, e = d.State(f.ctx); client.Status(e) != 401 {
		t.Fatal("rejected member authorized")
	}
	invite, e = f.a.Invite(f.ctx)
	must(t, e)
	must(t, d.Reapply(f.ctx, invite.Code))
	must(t, f.a.Admin(f.ctx, d.Config.ID, "approve", d.Config.Member.Fingerprint()))
	state(t, d)
	if d.NeverApproved() {
		t.Fatal("approved device can reapply")
	}
	must(t, f.a.Admin(f.ctx, d.Config.ID, "revoke", ""))
	if e = d.Reapply(f.ctx, invite.Code); e == nil {
		t.Fatal("revoked device readmitted")
	}
}

func TestLocalExportSessionIsScopedAndRevocable(t *testing.T) {
	f := setup(t)
	key := []byte("user-confirmed export")
	j := f.send("单次解锁.txt", key, "办公 PC")
	must(t, f.b.Receive(f.ctx, j))
	if _, a, err := client.UnlockSession(f.b.Dir, testPass, f.c); err == nil || a != nil {
		t.Fatal("another receiver reused an unlocked device")
	}
	_, wrong, err := client.UnlockSession(f.c.Dir, testPass, f.c)
	must(t, err)
	defer wrong.Close()
	if _, err = f.b.ExportUnlocked(f.ctx, j.ID, "", wrong); err == nil {
		t.Fatal("wrong device exported")
	}
	loaded, access, err := client.UnlockSession(f.b.Dir, testPass, nil)
	must(t, err)
	defer loaded.Close()
	defer access.Close()
	if _, err = os.Stat(loaded.ExportDir()); !os.IsNotExist(err) {
		t.Fatal("unlock auto-exported file")
	}
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, err = loaded.ExportUnlocked(ctx, j.ID, "", access); err == nil {
		t.Fatal("cancelled session exported")
	}
	path, err := loaded.ExportUnlocked(f.ctx, j.ID, "", access)
	must(t, err)
	other, err := loaded.ExportUnlocked(f.ctx, j.ID, "", access)
	must(t, err)
	if path == other {
		t.Fatal("repeat export overwrote a file")
	}
	for _, p := range []string{path, other} {
		b, err := os.ReadFile(p)
		must(t, err)
		if !bytes.Equal(b, key) {
			t.Fatal("wrong exported content")
		}
	}
	access.Close()
	if _, err = loaded.ExportUnlocked(f.ctx, j.ID, "", access); err == nil {
		t.Fatal("locked session exported")
	}
	if _, err = loaded.ExportUnlocked(f.ctx, j.ID, "", nil); err == nil {
		t.Fatal("nil session exported")
	}
}
