//go:build !windows

package sysproxy

import "errors"

func acquire() (backend, func(), error) {
	return nil, nil, errors.New("system proxy management requires Windows")
}
