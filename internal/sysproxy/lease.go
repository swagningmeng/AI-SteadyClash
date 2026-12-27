// Package sysproxy leases the current user's default WinINet proxy settings.
// It never touches WinHTTP, VPN profiles or system environment variables.
package sysproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
)

const (
	direct     = 1
	manual     = 2
	pac        = 4
	autoDetect = 8
	bypass     = "localhost;127.*;[::1];<local>"
	journal    = "system-proxy.dpapi"
)

var ErrChanged = errors.New("system proxy was changed externally, keeping the user's settings")

type settings struct {
	Flags  uint32
	Server string
	Bypass string
}

type backend interface {
	read() (settings, error)
	write(settings) error
	notify() error
	seal([]byte) ([]byte, error)
	open([]byte) ([]byte, error)
}

type snapshot struct {
	Before settings
	Server string
}

func (s snapshot) target() settings {
	return settings{direct | manual, s.Server, bypass}
}

func validAddress(address string) bool {
	a, err := netip.ParseAddrPort(address)
	return err == nil && a.Addr() == netip.MustParseAddr("127.0.0.1") && a.Port() != 0 && a.String() == address
}

// Lease owns the user-wide exclusive handle until Close.
type Lease struct {
	close func() error
}

func (l *Lease) Close() error { return l.close() }

// Enable first recovers an interrupted lease from the same private directory.
// Call only after the mixed listener is ready, and close before stopping it.
func Enable(dir, address string) (*Lease, error) {
	if !validAddress(address) || dir == "" {
		return nil, errors.New("system proxy requires a private directory and 127.0.0.1:port")
	}
	b, unlock, err := acquire()
	if err != nil {
		return nil, err
	}
	return enable(b, filepath.Join(dir, journal), address, unlock)
}

// Restore recovers a previous abnormal exit. A live lease prevents recovery.
func Restore(dir string) error {
	if dir == "" {
		return errors.New("missing system proxy recovery directory")
	}
	b, unlock, err := acquire()
	if err != nil {
		return err
	}
	defer unlock()
	return recoverLease(b, filepath.Join(dir, journal))
}

func enable(b backend, path, address string, unlock func()) (lease *Lease, err error) {
	defer func() {
		if lease == nil {
			unlock()
		}
	}()
	if err := recoverLease(b, path); err != nil {
		return nil, err
	}
	before, err := b.read()
	if err != nil {
		return nil, err
	}
	if before.Flags&pac != 0 {
		return nil, errors.New("active PAC script conflicts with managed system proxy")
	}
	if before.Flags & ^uint32(direct|manual|autoDetect) != 0 {
		return nil, errors.New("unknown system proxy flags")
	}
	s := snapshot{before, address}
	if err := s.save(b, path); err != nil {
		return nil, err
	}
	// Recheck after disk I/O, just before changing the settings.
	current, err := b.read()
	if err != nil || current != before {
		if err == nil {
			err = ErrChanged
		}
		return nil, errors.Join(err, os.Remove(path))
	}
	if err := apply(b, s.target()); err != nil {
		return nil, errors.Join(err, s.restore(b, path))
	}
	return &Lease{close: sync.OnceValue(func() error {
		defer unlock()
		return s.restore(b, path)
	})}, nil
}

func apply(b backend, target settings) error {
	if err := b.write(target); err != nil {
		return err
	}
	if err := b.notify(); err != nil {
		return err
	}
	got, err := b.read()
	if err == nil && got != target {
		return errors.New("WinINet did not retain the requested settings")
	}
	return err
}

func (s snapshot) restore(b backend, path string) error {
	current, err := b.read()
	if err != nil {
		return err
	}
	switch {
	case current == s.Before:
		// A previous attempt may have restored the values but failed to notify.
		err = b.notify()
	case current.Server == s.Server && current.Flags == s.target().Flags:
		// If only the exception list was edited, keep that edit while
		// detaching the loopback listener that is about to stop.
		original := s.Before
		if current.Bypass != bypass {
			original.Bypass = current.Bypass
		}
		err = apply(b, original)
	default:
		// Never replay a stale snapshot over an external change.
		return errors.Join(ErrChanged, os.Remove(path))
	}
	if err != nil {
		return fmt.Errorf("restore system proxy (recovery record retained): %w", err)
	}
	return os.Remove(path)
}

const maxRecord = 1 << 20

func (s snapshot) save(b backend, path string) error {
	plain, err := json.Marshal(s)
	if err != nil {
		return err
	}
	data, err := b.seal(plain)
	if err != nil {
		return err
	}
	if len(data) == 0 || len(data) > maxRecord {
		return errors.New("invalid system proxy recovery record size")
	}
	// No system changes until the complete record has been flushed and closed.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func recoverLease(b backend, path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if len(data) == 0 || len(data) > maxRecord {
		return errors.New("invalid system proxy recovery record size")
	}
	plain, err := b.open(data)
	if err != nil {
		return err
	}
	var s snapshot
	if json.Unmarshal(plain, &s) != nil || !validAddress(s.Server) || s.Before.Flags & ^uint32(direct|manual|autoDetect) != 0 {
		return errors.New("invalid system proxy recovery record")
	}
	return s.restore(b, path)
}
