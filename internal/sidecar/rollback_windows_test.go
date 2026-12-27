package sidecar

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Simulate a Windows program opening the active file without FILE_SHARE_DELETE.
// It remains readable for rollback but a replacement rename must fail.
func TestLivePublishRollback(t *testing.T) {
	exe := os.Getenv("MIHOMO_EXE")
	if exe == "" {
		t.Skip("set MIHOMO_EXE for live local integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	o := localOptions(t)
	s, err := Open(exe, t.TempDir(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	raw := []byte("proxies: [{name: old, type: http, server: 127.0.0.1, port: 34121}]")
	nodes, err := s.Install(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.Lock(ctx, nodes[0]); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	_, err = s.Refresh(ctx, bytes.Replace(raw, []byte("old"), []byte("other"), 1), o.Mode, nil)
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("expected rollback, got %v", err)
	}
	after, err := os.ReadFile(s.Path())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("active configuration changed")
	}
	if got, err := s.Current(ctx); err != nil || got != "old" {
		t.Fatalf("lost selection: %s, %v", got, err)
	}
}
