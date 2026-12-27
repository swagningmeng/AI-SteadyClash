package tray

import (
	"context"
	"os"
	"testing"
	"time"
	"unsafe"
)

func TestTrayABI(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 && (unsafe.Sizeof(windowClass{}) != 80 || unsafe.Sizeof(message{}) != 48 || unsafe.Sizeof(notifyData{}) != 976) {
		t.Fatal("unexpected Win64 tray structure layout")
	}
}

// This opt-in test requires an interactive desktop running Explorer. It adds
// and updates a real tray icon but never opens a browser or clicks the UI.
func TestExplorerLifecycle(t *testing.T) {
	if os.Getenv("AI_STEADY_TRAY_TEST") != "1" {
		t.Skip("set AI_STEADY_TRAY_TEST=1 on a desktop")
	}
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		calls := 0
		err := Run(ctx, Menu{
			Snapshot: func() State {
				calls++
				if calls == 1 {
					Update()
					return State{Status: "初始化"}
				}
				cancel()
				return State{Current: "AI-SteadyClash", Country: "JP", Status: "正常", Ready: true}
			},
			Action: func(string) {},
		})
		cancel()
		if err != nil || calls < 2 || current.Load() != nil {
			t.Fatalf("tray state calls=%d err=%v", calls, err)
		}
	}
}
