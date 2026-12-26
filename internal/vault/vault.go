// Package vault protects local credentials. The background worker only needs
// the first compartment. Only an unlocked desktop session (or an explicit CLI
// export) has access to the wrapping key for the second compartment.
package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"senddock/internal/proto"
)

const (
	Mac      = "mac-keychain"
	Password = "argon2id"
	Filename = "device.vault"
)

type envelope struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	Mode    string `json:"mode"`
	Salt    []byte `json:"salt,omitempty"`
	Profile []byte `json:"profile"`
	Files   []byte `json:"files"`
}

func Supported() bool                 { return systemAvailable }
func Path(dir string) string          { return filepath.Join(dir, Filename) }
func Mode(dir string) (string, error) { v, e := read(dir); return v.Mode, e }
func read(dir string) (envelope, error) {
	var v envelope
	b, e := os.ReadFile(Path(dir))
	if e != nil {
		return v, e
	}
	if len(b) > 128<<10 || json.Unmarshal(b, &v) != nil || v.Version != 2 || !proto.ValidID(v.ID) || len(v.Profile) < 28 || len(v.Files) < 28 ||
		((v.Mode != Mac && v.Mode != Password) || v.Mode == Password && len(v.Salt) != 32) {
		return envelope{}, errors.New("密钥保险库损坏，无法解锁")
	}
	return v, nil
}
func ValidPassword(pass string) error {
	if len(pass) > 1024 || utf8.RuneCountInString(strings.TrimSpace(pass)) < 14 {
		return errors.New("请设置至少 14 个字符的独立口令，建议使用密码管理器生成")
	}
	return nil
}
func (v envelope) aad(part string) []byte {
	return []byte("SendDock/local-vault/v2/" + v.ID + "/" + v.Mode + "/" + part)
}
func (v envelope) key(part, pass, reason string, create bool) ([]byte, error) {
	switch v.Mode {
	case Password:
		if e := ValidPassword(pass); e != nil {
			return nil, e
		}
		// Independent salts for the two encrypted compartments. Fixed resource
		// bounds prevent a modified local file from controlling KDF parameters.
		salt := append([]byte(part+"/"), v.Salt...)
		return argon2.IDKey([]byte(pass), salt, 3, 64*1024, 4, 32), nil
	case Mac:
		return systemKey(v.ID+"-"+part, reason, create)
	}
	return nil, errors.New("不支持的解锁方式")
}
func (v envelope) wrap(part, pass, reason string, create bool, src []byte) ([]byte, error) {
	key, e := v.key(part, pass, reason, create)
	if e != nil {
		return nil, e
	}
	defer clear(key)
	return v.crypt(part, key, create, src)
}
func (v envelope) crypt(part string, key []byte, create bool, src []byte) ([]byte, error) {
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	aead, e := cipher.NewGCMWithRandomNonce(block)
	if e != nil {
		return nil, e
	}
	if create {
		return aead.Seal(nil, nil, src, v.aad(part)), nil
	}
	out, e := aead.Open(nil, nil, src, v.aad(part))
	if e != nil {
		return nil, errors.New("解锁失败，口令不正确或保险库已被修改")
	}
	return out, nil
}
func Prepare(id, mode, pass string, profile, files []byte) ([]byte, error) {
	if !proto.ValidID(id) {
		return nil, errors.New("本机设备 ID 无效")
	}
	v := envelope{Version: 2, ID: id, Mode: mode}
	if mode == Password {
		v.Salt = make([]byte, 32)
		if _, e := rand.Read(v.Salt); e != nil {
			return nil, e
		}
	}
	var e error
	if v.Profile, e = v.wrap("profile", pass, "", true, profile); e != nil {
		return nil, fmt.Errorf("保存设备身份失败，%w", e)
	}
	if v.Files, e = v.wrap("files", pass, "", true, files); e != nil {
		return nil, fmt.Errorf("保存文件密钥失败，%w", e)
	}
	return json.Marshal(v)
}
func Open(dir, pass, reason string, files bool) ([]byte, error) {
	v, e := read(dir)
	if e != nil {
		return nil, e
	}
	if files {
		return v.wrap("files", pass, reason, false, v.Files)
	}
	return v.wrap("profile", pass, reason, false, v.Profile)
}
