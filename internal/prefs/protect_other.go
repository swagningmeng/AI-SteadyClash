//go:build !windows

package prefs

import "errors"

func protect([]byte, bool) ([]byte, error) {
	return nil, errors.New("加密设置仅支持 Windows")
}
