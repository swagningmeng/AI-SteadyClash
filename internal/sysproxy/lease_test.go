package sysproxy

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// No test calls acquire, Enable, Restore, or any Windows API.
type simulated struct {
	current                settings
	writes, signals, reads int
	failSignal, failWrite  int
	onRead                 func(int)
}

func (s *simulated) read() (settings, error) {
	s.reads++
	if s.onRead != nil {
		s.onRead(s.reads)
	}
	return s.current, nil
}
func (s *simulated) write(v settings) error {
	s.writes++
	if s.writes == s.failWrite {
		return errors.New("write failed")
	}
	s.current = v
	return nil
}
func (s *simulated) notify() error {
	s.signals++
	if s.signals == s.failSignal {
		return errors.New("notify failed")
	}
	return nil
}
func (*simulated) seal(data []byte) ([]byte, error) { return data, nil }
func (*simulated) open(data []byte) ([]byte, error) { return data, nil }

const local = "127.0.0.1:17891"

func TestLoopbackOnly(t *testing.T) {
	for _, s := range []string{"localhost:8080", "127.0.0.2:123", "[::1]:123", "192.0.2.3:8080", "127.0.0.1:0", "127.0.0.1:080", "127.0.0.1:8000;bad"} {
		if validAddress(s) {
			t.Fatal("accepted", s)
		}
	}
	if !validAddress(local) {
		t.Fatal("rejected canonical endpoint")
	}
}

func TestRoundTrip(t *testing.T) {
	for _, original := range []settings{
		{Flags: direct},
		{Flags: direct | autoDetect},
		{direct | manual, "https=example.test:4321", "*.corp;10.*"},
	} {
		path := filepath.Join(t.TempDir(), journal)
		b := &simulated{current: original}
		released := 0
		l, err := enable(b, path, local, func() { released++ })
		if err != nil {
			t.Fatal(err)
		}
		if b.current != (settings{direct | manual, local, "localhost;127.*;[::1];<local>"}) || released != 0 {
			t.Fatal("unexpected lease")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		if l.Close() != nil || l.Close() != nil || released != 1 || b.current != original || b.signals != 2 {
			t.Fatal("did not restore exactly once")
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("stale journal")
		}
	}
}

func TestCrashAndFailedRestore(t *testing.T) {
	path := filepath.Join(t.TempDir(), journal)
	original := settings{direct | autoDetect, "", "private.test"}
	b := &simulated{current: original, failWrite: 2}
	if _, err := enable(b, path, local, func() {}); err != nil {
		t.Fatal(err)
	}
	// Simulate losing the live lease and a failed first recovery.
	if err := recoverLease(b, path); err == nil {
		t.Fatal("expected restore failure")
	}
	if err := recoverLease(b, path); err != nil {
		t.Fatal(err)
	}
	if b.current != original {
		t.Fatal("lost prior settings")
	}
	if err := recoverLease(b, path); err != nil {
		t.Fatal(err)
	}
}

func TestProtectExternalChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), journal)
	b := &simulated{current: settings{Flags: direct}}
	l, err := enable(b, path, local, func() {})
	if err != nil {
		t.Fatal(err)
	}
	external := settings{direct | manual, "example.test:8888", "*.internal"}
	b.current = external
	if !errors.Is(l.Close(), ErrChanged) || b.current != external || b.writes != 1 {
		t.Fatal("external proxy overwritten")
	}
	b.onRead = func(n int) {
		if n == 2 {
			b.current = settings{Flags: direct | pac}
		}
	}
	b.reads = 0
	if _, err := enable(b, path, local, func() {}); !errors.Is(err, ErrChanged) || b.writes != 1 {
		t.Fatal("concurrent change ignored")
	}
}

func TestPreserveBypassEdit(t *testing.T) {
	b := &simulated{current: settings{Flags: direct}}
	l, err := enable(b, filepath.Join(t.TempDir(), journal), local, func() {})
	if err != nil {
		t.Fatal(err)
	}
	b.current.Bypass = "*.office.test"
	if err := l.Close(); err != nil || b.current != (settings{Flags: direct, Bypass: "*.office.test"}) {
		t.Fatalf("concurrent bypass edit lost or stale server left behind: %v", err)
	}
}

func TestFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), journal)
	b := &simulated{current: settings{Flags: direct | pac}}
	if _, err := enable(b, path, local, func() {}); err == nil || b.writes != 0 {
		t.Fatal("ignored active PAC")
	}
	before := settings{Flags: direct}
	b.current, b.failSignal = before, 1
	released := false
	if _, err := enable(b, path, local, func() { released = true }); err == nil || !released || b.current != before {
		t.Fatal("notification error failed to roll back")
	}
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	b.writes = 0
	if _, err := enable(b, path, local, func() {}); err == nil || b.writes != 0 {
		t.Fatal("corrupt recovery record was ignored")
	}
}
