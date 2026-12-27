//go:build !windows

package configgen

import "os"

func protect(f *os.File) error { return f.Chmod(0600) }
