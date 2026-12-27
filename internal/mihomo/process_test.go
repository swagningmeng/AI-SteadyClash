package mihomo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Re-exec this test binary with the real core's argument shape. The exact
// fixture name avoids intercepting regular test runner invocations.
const fixtureFile = "模拟 sidecar.yaml"

func init() {
	a := os.Args
	if len(a) < 5 || a[1] != "-d" || a[3] != "-f" || filepath.Base(a[4]) != fixtureFile {
		return
	}
	dir, err := os.Getwd()
	if err != nil || !strings.EqualFold(dir, a[2]) || !filepath.IsAbs(a[4]) {
		os.Exit(9)
	}
	if os.Getenv("CLASH_POST_UP") != "" || os.Getenv("CLASH_CONFIG_STRING") != "" ||
		os.Getenv("SKIP_SAFE_PATH_CHECK") != "" || os.Getenv("CLASH_OVERRIDE_SECRET") != "" {
		os.Exit(8)
	}
	data, err := os.ReadFile(a[4])
	if err != nil || string(data) != "ok" {
		fmt.Fprintln(os.Stderr, "SECRET that must not appear in daemon diagnostics")
		os.Exit(7)
	}
	if len(a) == 6 && a[5] == "-t" {
		os.Exit(0)
	}
	if len(a) != 5 || os.WriteFile("ready", []byte("ok"), 0600) != nil {
		os.Exit(6)
	}
	time.Sleep(time.Minute)
	os.Exit(5)
}

func processFixture(t *testing.T) (*Process, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "core 测试 & data")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p := &Process{Executable: exe, Dir: dir}
	t.Cleanup(func() { _ = p.Stop() })
	path := filepath.Join(dir, fixtureFile)
	if err := os.WriteFile(path, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	return p, path
}

func TestProcessCheck(t *testing.T) {
	for _, key := range []string{"CLASH_POST_UP", "CLASH_CONFIG_STRING", "CLASH_OVERRIDE_SECRET", "SKIP_SAFE_PATH_CHECK"} {
		t.Setenv(key, "poison")
	}
	p, path := processFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := p.Check(ctx, path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Check(ctx, path); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("unexpected check error: %v", err)
	}
	if err := p.Start(ctx, path); err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected early exit result: %v", err)
	}
	if err := p.Start(ctx, path+".missing"); err == nil {
		t.Fatal("started with missing config")
	}
	cancel()
	if err := p.Start(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled context: %v", err)
	}
}

func TestProcessLifecycle(t *testing.T) {
	p, path := processFixture(t)
	if p.PID() != 0 || p.Done() != nil || p.Wait() == nil || p.Stop() != nil {
		t.Fatal("unexpected initial state")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := p.Start(ctx, path); err != nil {
		t.Fatal(err)
	}
	done := p.Done()
	if p.PID() <= 0 || done == nil || p.Start(ctx, path) == nil {
		t.Fatal("expected exactly one running sidecar")
	}
	for {
		if _, err := os.Stat(filepath.Join(p.Dir, "ready")); err == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("early exit: %v", p.Wait())
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("child survived context cancellation")
	}
	if !errors.Is(p.Wait(), context.Canceled) || p.PID() != 0 {
		t.Fatalf("unexpected wait result: %v", p.Wait())
	}
	if err := p.Start(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if p.Done() == done || p.Stop() != nil || p.Stop() != nil || p.PID() != 0 {
		t.Fatal("restart or idempotent stop failed")
	}
}
