package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/prefs"
)

func startDesktop(t *testing.T, dir, core string) (*App, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	app := New(dir, core, nil)
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error("desktop shutdown", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("desktop shutdown timed out")
		}
	})
	t.Cleanup(stop)
	waitDesktop(t, app, "")
	return app, stop
}

func waitDesktop(t *testing.T, app *App, phase string) State {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		s := app.Snapshot()
		if !s.Busy && (phase == "" || phase == s.Phase) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %q, got phase=%q busy=%t error=%s", phase, s.Phase, s.Busy, s.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestFreshDesktop(t *testing.T) {
	app, stop := startDesktop(t, t.TempDir(), "")
	st := app.Snapshot()
	if st.Configured || st.Running || st.TUN || st.System || st.Error != "" || st.MixedPort != 7890 ||
		!slices.Equal(st.Regions, []string{"US", "SG", "JP", "TW"}) || st.Locked != "" || st.Phase != "stopped" {
		t.Fatal("unexpected first-run state")
	}
	for _, kind := range []string{"refresh", "region", "next", "retry", "unknown", "save"} {
		if err := app.Do(t.Context(), Action{Kind: kind}); err == nil {
			t.Fatalf("%q accepted without a subscription", kind)
		}
	}
	stop()
	if err := app.Do(t.Context(), Action{Kind: "refresh"}); !errors.Is(err, ErrStopped) {
		t.Fatalf("command after shutdown: %v", err)
	}
}

func reservePort(t *testing.T) (int, net.Listener) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.Addr().(*net.TCPAddr).Port, l
}

func checkPort(t *testing.T, port int, listening bool) {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	if listening {
		c, err := net.DialTimeout("tcp4", addr, time.Second)
		if err != nil {
			t.Fatal("missing mixed listener", err)
		}
		c.Close()
		return
	}
	l, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal("listener still held", err)
	}
	l.Close()
}

// The real core's only outbound is a loopback CONNECT proxy which refuses
// every tunnel. No external endpoint is contacted or OS proxy lease acquired.
func TestDesktopLiveMihomo(t *testing.T) {
	core := os.Getenv("MIHOMO_EXE")
	if core == "" {
		t.Skip("set MIHOMO_EXE for desktop integration")
	}
	for _, port := range []int{19090, 19100, 19101, 19102, 19103, 19104} {
		l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Skipf("desktop port %d is already in use", port)
		}
		l.Close()
	}
	var attempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "CONNECT" && r.Host == "chatgpt.com:443" {
			attempts.Add(1)
		}
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(upstream.Close)
	dir := t.TempDir()
	source := filepath.Join(dir, "private-subscription.yaml")
	writeSource := func(node string) {
		t.Helper()
		raw := fmt.Sprintf("proxies:\n  - {name: %s, type: http, server: 127.0.0.1, port: %d, username: test, password: private-test-password}\n",
			node, upstream.Listener.Addr().(*net.TCPAddr).Port)
		if err := os.WriteFile(source, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeSource("First")
	app, stop := startDesktop(t, dir, core)
	do := func(a Action) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if err := app.Do(ctx, a); err != nil {
			t.Fatalf("desktop %s: %v", a.Kind, err)
		}
	}
	port, reservation := reservePort(t)
	reservation.Close()
	settings := Action{Kind: "save", Source: source, Regions: []string{"JP", "US"}, MixedPort: port, RefreshHours: 8}
	do(settings)
	state := waitDesktop(t, app, "blocked")
	if !state.Configured || !state.Running || state.SourceKind != "file" || state.Current != "" || state.Error == "" ||
		state.System || state.TUN || len(state.Candidates) != 1 || state.Candidates[0].Name != "First" ||
		state.Candidates[0].CheckedAt == "" || state.Candidates[0].Trace || attempts.Load() == 0 {
		t.Fatal("failed local probe did not produce a blocked state")
	}
	checkPort(t, port, true)
	data, err := json.Marshal(state)
	if err != nil || bytes.Contains(data, []byte("private-")) || bytes.Contains(data, []byte(`"source"`)) {
		t.Fatal("subscription or proxy credentials reached public state")
	}
	for _, a := range []Action{{Kind: "region", Region: "HK"}, {Kind: "unknown"}, {Kind: "next"}} {
		if err := app.Do(t.Context(), a); err == nil {
			t.Fatal("unexpectedly accepted", a.Kind)
		}
	}
	do(Action{Kind: "region", Region: "jp"})
	if s := waitDesktop(t, app, "blocked"); s.Locked != "JP" || s.Current != "" {
		t.Fatal("failed to lock a region without healthy candidates")
	}
	writeSource("Second")
	do(Action{Kind: "refresh"})
	if s := waitDesktop(t, app, "blocked"); len(s.Candidates) != 1 || s.Candidates[0].Name != "Second" {
		t.Fatal("new inventory did not become active")
	}
	// Reject invalid content and an unavailable listener while retaining
	// the installed runtime file, the saved preferences and the old port.
	runtimeFile := filepath.Join(dir, configgen.RuntimeName)
	before, err := os.ReadFile(runtimeFile)
	if err != nil {
		t.Fatal(err)
	}
	writeSource("REJECT")
	if err := app.Do(t.Context(), Action{Kind: "refresh"}); err == nil {
		t.Fatal("accepted reserved node")
	}
	settings.Source, settings.Locked, settings.Processes = "", "JP", []string{"local-test.exe"}
	newPort, conflict := reservePort(t)
	settings.MixedPort = newPort
	if err := app.Do(t.Context(), settings); err == nil {
		t.Fatal("accepted occupied port")
	}
	after, err := os.ReadFile(runtimeFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed refresh overwrote working configuration")
	}
	saved, err := prefs.Load(dir)
	if err != nil || saved.Source != source || saved.Locked != "JP" || saved.MixedPort != port || len(saved.Processes) != 0 {
		t.Fatal("failed change overwrote saved preferences", err)
	}
	checkPort(t, port, true)
	conflict.Close()
	// Reuse the verified runtime file when editing settings, even though
	// the original source file currently contains an invalid inventory.
	do(settings)
	checkPort(t, port, false)
	checkPort(t, newPort, true)
	if s := waitDesktop(t, app, "blocked"); s.MixedPort != newPort || !slices.Equal(s.Processes, settings.Processes) {
		t.Fatal("changed mixed port or process list missing")
	}
	stop()
	checkPort(t, newPort, false)
	if s := app.Snapshot(); s.Running || s.System || s.TUN || s.Phase != "stopped" {
		t.Fatal("shutdown state")
	}
	writeSource("Second")
	restored, finish := startDesktop(t, dir, core)
	s := waitDesktop(t, restored, "blocked")
	if s.MixedPort != newPort || s.Locked != "JP" || s.RefreshHours != 8 || !slices.Equal(s.Processes, settings.Processes) ||
		s.TUN || s.System || !s.Running || !s.Configured {
		t.Fatal("cold restart did not restore preferences safely")
	}
	checkPort(t, newPort, true)
	finish()
	checkPort(t, newPort, false)
}
