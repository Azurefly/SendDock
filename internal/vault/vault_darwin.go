//go:build darwin && cgo

package vault

/*
#cgo CFLAGS: -mmacosx-version-min=13.0 -Wno-deprecated-declarations
#cgo LDFLAGS: -framework Foundation -framework LocalAuthentication -framework Security
#include <stdlib.h>
int SDKeychain(const char*, const char*, int, unsigned char*, unsigned char*);
*/
import "C"
import (
	"crypto/rand"
	"errors"
	"fmt"
	"unsafe"
)

const systemAvailable = true

func systemUnlock(id, reason string) ([]byte, []byte, error) {
	files := make([]byte, 32)
	profile, err := keychain(id+"-profile", reason, false, (*C.uchar)(unsafe.Pointer(&files[0])))
	if err != nil {
		clear(files)
		return nil, nil, err
	}
	return profile, files, nil
}

func systemKey(account, reason string, create bool) ([]byte, error) {
	return keychain(account, reason, create, nil)
}

func keychain(account, reason string, create bool, alsoFiles *C.uchar) ([]byte, error) {
	a := C.CString(account)
	defer C.free(unsafe.Pointer(a))
	r := C.CString(reason)
	defer C.free(unsafe.Pointer(r))
	buf := make([]byte, 32)
	var add C.int
	if create {
		if _, e := rand.Read(buf); e != nil {
			return nil, e
		}
		add = 1
	}
	code := int(C.SDKeychain(a, r, add, (*C.uchar)(unsafe.Pointer(&buf[0])), alsoFiles))
	if code != 0 {
		clear(buf)
		if code == -128 {
			return nil, errors.New("未通过系统身份验证，操作已取消")
		}
		return nil, fmt.Errorf("无法使用当前用户的登录钥匙串（系统错误 %d），请确认钥匙串已解锁", code)
	}
	return buf, nil
}
