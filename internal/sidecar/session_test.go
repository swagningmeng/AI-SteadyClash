package sidecar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"aisteadyclash/internal/configgen"
)

func TestExclusiveDirectory(t *testing.T) {
	dir := t.TempDir()
	o := configgen.Defaults()
	s, err := Open("unused", dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if other, err := Open("unused", dir, o); err == nil {
		other.Close()
		t.Fatal("state directory used twice")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open("unused", dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err := again.Start(t.Context()); err == nil {
		t.Fatal("started before install")
	}
}

func localOptions(t *testing.T) configgen.Options {
	o := configgen.Defaults()
	o.ManualDaily = true
	for range 80 {
		port := 20000 + rand.IntN(24000)
		var listeners []net.Listener
		for i := 0; i < configgen.ProbeCount+2; i++ {
			l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port+i))
			if err != nil {
				break
			}
			listeners = append(listeners, l)
		}
		for _, l := range listeners {
			l.Close()
		}
		if len(listeners) == configgen.ProbeCount+2 {
			o.MixedPort = port
			o.ControllerPort = port + 1
			o.ProbeBase = port + 2
			return o
		}
	}
	t.Fatal("no spare local port range")
	return o
}

func TestSessionWithMihomo(t *testing.T) {
	exe := os.Getenv("MIHOMO_EXE")
	if exe == "" {
		t.Skip("set MIHOMO_EXE for live local integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	o := localOptions(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "local.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(exe, t.TempDir(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	nodes, err := s.Install(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	expect := func(want string) {
		t.Helper()
		got, err := s.Current(ctx)
		if err != nil || got != want {
			t.Fatalf("current=%q err=%v, want %q", got, err, want)
		}
	}
	expect(configgen.Blocked)
	if err = s.Lock(ctx, nodes[0]); err != nil {
		t.Fatal(err)
	}
	expect(nodes[0].Name)
	// Five independent selectors, and a sixth request must wait or cancel.
	held := make(chan string, configgen.ProbeCount)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var wg sync.WaitGroup
	for range configgen.ProbeCount {
		wg.Go(func() {
			err := s.WithProbe(ctx, nodes[1], func(u *url.URL) error {
				held <- u.Host
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	hosts := map[string]bool{}
	for range configgen.ProbeCount {
		select {
		case h := <-held:
			hosts[h] = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if len(hosts) != configgen.ProbeCount {
		t.Fatal("shared probe listener")
	}
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if err = s.WithProbe(short, nodes[1], func(*url.URL) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sixth probe: %v", err)
	}
	expect(nodes[0].Name)
	unblock()
	wg.Wait()

	before, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Refresh(ctx, []byte("proxies: []"), o.Mode, nil); err == nil {
		t.Fatal("empty refresh accepted")
	}
	invalid := []byte("proxies: [{name: Bad, type: ss, server: 127.0.0.1, port: 1234, cipher: not-a-cipher, password: private}]")
	if _, err = s.Refresh(ctx, invalid, o.Mode, nil); err == nil {
		t.Fatal("bad cipher accepted")
	}
	after, err := os.ReadFile(s.Path())
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed refresh changed active file")
	}
	expect(nodes[0].Name)
	changed := bytes.ReplaceAll(raw, []byte("31082"), []byte("32082"))
	if _, err = s.Refresh(ctx, changed, o.Mode, []string{"helper.exe"}); err != nil {
		t.Fatal(err)
	}
	expect(nodes[0].Name)
	if err = s.Lock(ctx, nodes[1]); !errors.Is(err, errStale) {
		t.Fatal("stale ID selected")
	}
	changed = bytes.ReplaceAll(changed, []byte("31081"), []byte("32081"))
	if _, err = s.Refresh(ctx, changed, o.Mode, nil); err != nil {
		t.Fatal(err)
	}
	expect(configgen.Blocked)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("core still running")
	}
}
