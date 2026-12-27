//go:build !windows

package desktop

func elevated() bool { return false }
