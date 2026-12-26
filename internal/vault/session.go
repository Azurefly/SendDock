package vault

import (
	"errors"
	"sync"
)

// FileAccess is deliberately separate from the background receiver. It holds
// only the key that opens the file compartment, never a password or a parsed
// file identity. There is no on-disk session ticket.
type FileAccess struct {
	mu  sync.Mutex
	id  string
	key []byte
}

// Unlock reads both compartments' keys under one owner verification. The
// device profile is authenticated now. Files remain sealed until export.
func Unlock(dir, pass, reason string) ([]byte, *FileAccess, error) {
	v, err := read(dir)
	if err != nil {
		return nil, nil, err
	}
	var profileKey, fileKey []byte
	switch v.Mode {
	case Mac:
		profileKey, fileKey, err = systemUnlock(v.ID, reason)
	case Password:
		profileKey, err = v.key("profile", pass, reason, false)
	default:
		return nil, nil, errors.New("不支持的解锁方式")
	}
	if err != nil {
		return nil, nil, err
	}
	defer clear(profileKey)
	profile, err := v.crypt("profile", profileKey, false, v.Profile)
	if err != nil {
		clear(fileKey)
		return nil, nil, err
	}
	if v.Mode == Password {
		fileKey, err = v.key("files", pass, reason, false)
		if err != nil {
			clear(profile)
			return nil, nil, err
		}
	}
	return profile, &FileAccess{id: v.ID, key: fileKey}, nil
}

func (a *FileAccess) OpenFiles(dir, device string) ([]byte, error) {
	if a == nil {
		return nil, errors.New("请先解锁本机")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.key) == 0 {
		return nil, errors.New("本机已锁定")
	}
	v, err := read(dir)
	if err != nil {
		return nil, err
	}
	if device != a.id || v.ID != device {
		return nil, errors.New("解锁会话与本机设备不一致")
	}
	return v.crypt("files", a.key, false, v.Files)
}

// Close revokes all references, even ones held by a pending request.
func (a *FileAccess) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.key)
	a.key = nil
}
