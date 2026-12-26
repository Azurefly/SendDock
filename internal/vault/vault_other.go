//go:build !darwin || !cgo

package vault

import "errors"

const systemAvailable = false

func systemUnlock(id, reason string) ([]byte, []byte, error) {
	return nil, nil, errors.New("当前构建无法使用 Mac 登录钥匙串")
}

func systemKey(account, reason string, create bool) ([]byte, error) {
	return nil, errors.New("此版本无法使用 Mac 钥匙串，请使用原生 Mac 应用或独立口令")
}
