package vault

import (
	"bytes"
	"encoding/json"
	"os"
	"senddock/internal/proto"
	"testing"
)

func TestVaultTamperAndSeparation(t *testing.T) {
	d := t.TempDir()
	const pass = "example passphrase only for this test"
	secret := []byte("private file key fixture")
	profile := []byte("private profile fixture")
	b, e := Prepare(proto.ID(), Password, pass, profile, secret)
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(b, secret) || bytes.Contains(b, profile) || bytes.Contains(b, []byte(pass)) {
		t.Fatal("plaintext in vault")
	}
	save := func(x []byte) {
		if e := proto.Atomic(Path(d), x); e != nil {
			t.Fatal(e)
		}
	}
	save(b)
	if _, e := Open(d, "incorrect password fixture", "", true); e == nil {
		t.Fatal("wrong password accepted")
	}
	for _, files := range []bool{false, true} {
		raw, e := Open(d, pass, "", files)
		want := profile
		if files {
			want = secret
		}
		if e != nil || !bytes.Equal(raw, want) {
			t.Fatal("compartment unlock", e)
		}
	}
	var v envelope
	if e = json.Unmarshal(b, &v); e != nil {
		t.Fatal(e)
	}
	v.Files, v.Profile = v.Profile, v.Files
	b, _ = json.Marshal(v)
	save(b)
	if _, e := Open(d, pass, "", true); e == nil {
		t.Fatal("compartment swap accepted")
	}
	v.Files, v.Profile = v.Profile, v.Files
	v.Files[len(v.Files)-1] ^= 1
	b, _ = json.Marshal(v)
	save(b)
	if _, e := Open(d, pass, "", true); e == nil {
		t.Fatal("edited file key accepted")
	}
	if _, e := Open(d, pass, "", false); e != nil {
		t.Fatal("device profile lost", e)
	}
}

func TestUnlockOneProcessAndClearAccess(t *testing.T) {
	const pass = "fixture vault desktop password 1"
	id := proto.ID()
	d := t.TempDir()
	original := []byte("fixture sealed file identity")
	payload, err := Prepare(id, Password, pass, []byte("profile"), original)
	if err != nil {
		t.Fatal(err)
	}
	if err = proto.Atomic(Path(d), payload); err != nil {
		t.Fatal(err)
	}
	if profile, a, err := Unlock(d, "another fixture password", "fixture"); err == nil || profile != nil || a != nil {
		t.Fatal("bad passphrase granted one of the compartments")
	}
	profile, a, err := Unlock(d, pass, "fixture")
	if err != nil || string(profile) != "profile" {
		t.Fatal("cannot unlock profile", err)
	}
	defer a.Close()
	if _, err = a.OpenFiles(d, proto.ID()); err == nil {
		t.Fatal("session authorized different identity")
	}
	for i := 0; i < 3; i++ {
		opened, err := a.OpenFiles(d, id)
		if err != nil || !bytes.Equal(opened, original) {
			t.Fatal("cannot reuse session", err)
		}
		clear(opened)
	}
	if data, err := json.Marshal(a); err != nil || string(data) != "{}" {
		t.Fatal("serialized session access")
	}
	var v envelope
	if err = json.Unmarshal(payload, &v); err != nil {
		t.Fatal(err)
	}
	v.Files[0] ^= 1
	changed, _ := json.Marshal(v)
	if err = proto.Atomic(Path(d), changed); err != nil {
		t.Fatal(err)
	}
	if _, err = a.OpenFiles(d, id); err == nil {
		t.Fatal("export ignored changed vault")
	}
	if err = proto.Atomic(Path(d), payload); err != nil {
		t.Fatal(err)
	}
	key := a.key
	a.Close()
	if len(key) != 32 || !bytes.Equal(key, make([]byte, 32)) || a.key != nil {
		t.Fatal("lock retained wrapping key")
	}
	if _, err = a.OpenFiles(d, id); err == nil {
		t.Fatal("closed session could read file identity")
	}
	if after, err := os.ReadFile(Path(d)); err != nil || !bytes.Equal(after, payload) {
		t.Fatal("session actions changed vault")
	}
}
