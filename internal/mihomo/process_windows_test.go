package mihomo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Launch an intermediate owner. A hard kill prevents Go defers and context
// cancellation from masking a missing or incorrectly inherited job handle.
func TestProcessJobOwnerExit(t *testing.T) {
	const marker = "AISTEADY_TEST_JOB_OWNER"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv(marker); dir != "" {
		core := &Process{Executable: exe, Dir: dir}
		if err := core.Start(t.Context(), filepath.Join(dir, fixtureFile)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(core.PID())), 0600); err != nil {
			t.Fatal(err)
		}
		t.Fatal("unexpected core exit", core.Wait())
	}
	p, _ := processFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestProcessJobOwnerExit$")
	cmd.Env = append(os.Environ(), marker+"="+p.Dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	var pid uint64
	for pid == 0 {
		data, _ := os.ReadFile(filepath.Join(p.Dir, "pid"))
		pid, _ = strconv.ParseUint(string(data), 10, 32)
		select {
		case <-ctx.Done():
			t.Fatal("owner failed to start core")
		case <-time.After(10 * time.Millisecond):
		}
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if result, err := windows.WaitForSingleObject(h, 5000); err != nil || result != windows.WAIT_OBJECT_0 {
		t.Fatalf("sidecar survived job owner: wait=%d err=%v", result, err)
	}
}
