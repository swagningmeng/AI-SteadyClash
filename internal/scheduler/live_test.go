package scheduler_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	randv2 "math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/mihomo"
	"aisteadyclash/internal/prober"
	"aisteadyclash/internal/scheduler"
	"aisteadyclash/internal/sidecar"
	"go.yaml.in/yaml/v3"
)

// Keys exist only for this test. Trust is limited to this prober, never the OS.
func liveTLS(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: []string{"chatgpt.com", "generativelanguage.googleapis.com"},
		NotBefore: root.NotBefore, NotAfter: root.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, roots
}

type localEdge struct {
	name, country string
	marker        byte
	delay         time.Duration
	offline       atomic.Bool
	traces        atomic.Int64
	failedAt      chan time.Time
}

func (e *localEdge) serve(t *testing.T, cfg *tls.Config) int {
	t.Helper()
	// Every CONNECT terminates here. No upstream dial or name lookup.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("unexpected upstream request")
			w.WriteHeader(400)
			return
		}
		if r.Host == "dial.chatgpt.com:443" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			return
		}
		switch r.Host {
		case "chatgpt.com:443", "generativelanguage.googleapis.com:443":
			s := tls.Server(conn, cfg)
			defer s.Close()
			req, err := http.ReadRequest(bufio.NewReader(s))
			if err != nil {
				return // cancellation may race a completed CONNECT
			}
			defer req.Body.Close()
			if req.URL.RawQuery != "" || req.Header.Get("Authorization") != "" || req.Header.Get("X-Goog-Api-Key") != "" || (req.Method != "GET" && req.Method != "HEAD") {
				t.Error("unexpected probe method, credentials or query")
				return
			}
			code, body := 200, ""
			switch req.Host + req.URL.Path {
			case "chatgpt.com/cdn-cgi/trace":
				e.traces.Add(1)
				time.Sleep(e.delay)
				body = "fl=local\nh=chatgpt.com\nloc=" + e.country + "\n"
			case "chatgpt.com/favicon.ico":
			case "generativelanguage.googleapis.com/":
				code = 404
			default:
				t.Error("unexpected probe target")
				return
			}
			if e.offline.Load() {
				select {
				case e.failedAt <- time.Now():
				default:
				}
				code, body = 403, ""
			}
			fmt.Fprintf(s, "HTTP/1.1 %d %s\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", code, http.StatusText(code), len(body), body)
		case "waiting.chatgpt.com:443":
			_, _ = io.Copy(io.Discard, rw.Reader)
		case "live.chatgpt.com:443", "daily.invalid:443":
			for {
				if _, err := rw.ReadByte(); err != nil {
					return
				}
				if _, err := conn.Write([]byte{e.marker}); err != nil {
					return
				}
			}
		default:
			t.Error("unexpected CONNECT destination")
		}
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().(*net.TCPAddr).Port
}

func liveOptions(t *testing.T) configgen.Options {
	t.Helper()
	o := configgen.Defaults()
	o.ManualDaily = true
	const count = configgen.ProbeCount + 2
	for range 64 {
		base := 18000 + randv2.IntN(28000)
		var held []net.Listener
		for i := range count {
			l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", base+i))
			if err != nil {
				break
			}
			held = append(held, l)
		}
		for _, l := range held {
			l.Close()
		}
		if len(held) == count {
			o.ControllerPort, o.MixedPort, o.ProbeBase = base, base+1, base+2
			return o
		}
	}
	t.Fatal("no free port range")
	return o
}

func localCore(t *testing.T, ctx context.Context, exe string, opts configgen.Options, raw []byte) (*sidecar.Session, []configgen.Node) {
	t.Helper()
	core, err := sidecar.Open(exe, t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := core.Close(); err != nil {
			t.Error(err)
		}
	})
	nodes, err := core.Install(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	// Keep routing/listeners intact, isolate DNS as well as all proxy endpoints.
	data, err := os.ReadFile(core.Path())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	local := []string{"127.0.0.1:9"}
	doc["dns"] = map[string]any{"enable": true, "default-nameserver": local, "nameserver": local}
	data, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(core.Path(), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = core.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return core, nodes
}

func openFlow(t *testing.T, addr, host string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err = fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("CONNECT returned %d", resp.StatusCode)
	}
	return c
}

func assertFlow(t *testing.T, c net.Conn, want byte) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	var got [1]byte
	if _, err := io.ReadFull(c, got[:]); err != nil || got[0] != want {
		t.Fatalf("expected stream via %c, got %q (%v)", want, got, err)
	}
}

func TestSchedulerLiveMihomo(t *testing.T) {
	exe := os.Getenv("MIHOMO_EXE")
	if exe == "" {
		t.Skip("set MIHOMO_EXE to run offline integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	tlsCfg, roots := liveTLS(t)
	primary := &localEdge{name: "US-A", country: "US", marker: 'A', delay: 15 * time.Millisecond, failedAt: make(chan time.Time, 1)}
	edges := []*localEdge{
		{name: "US-fake", country: "HK", marker: 'H'},
		{name: "SG", country: "SG", marker: 'S'},
		primary,
		{name: "US-B", country: "US", marker: 'B', delay: 95 * time.Millisecond},
		{name: "US-C", country: "US", marker: 'C', delay: 185 * time.Millisecond},
	}
	var raw strings.Builder
	raw.WriteString("proxies:\n")
	for _, edge := range edges {
		fmt.Fprintf(&raw, "  - {name: %q, type: http, server: 127.0.0.1, port: %d}\n", edge.name, edge.serve(t, tlsCfg))
	}
	opts := liveOptions(t)
	core, nodes := localCore(t, ctx, exe, opts, []byte(raw.String()))
	const stall = 1500 * time.Millisecond
	sched, err := scheduler.New(core, core.Events(), prober.NewWithRoots(core, roots), nodes, scheduler.Options{
		Policy: engine.Defaults(), Interval: 100 * time.Millisecond, Stall: stall, Heartbeat: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := runLive(t, ctx, cancel, sched)
	waitFor := func(want, country string) engine.Status {
		t.Helper()
		deadline := time.Now().Add(7 * time.Second)
		for {
			st := sched.Snapshot()
			if st.Current == want && st.Country == country {
				if got, err := core.Current(ctx); err != nil || got != want {
					t.Fatalf("selector=%q (%v), want %q", got, err, want)
				}
				return st
			}
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %s, got %+v", want, st)
			}
			select {
			case <-done:
				t.Fatal("scheduler exited early")
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	initial := waitFor(primary.name, "US")
	foundHK := false
	for _, r := range initial.Candidates {
		if r.Node.Name == "US-fake" && r.Country == "HK" && r.TraceOK {
			foundHK = true
		}
	}
	if !foundHK {
		t.Fatal("missing actual HK location behind fake US name")
	}
	// Deliberately pin the unrelated stream to the same leaf as the AI group.
	client, err := mihomo.NewClient(opts.Controller(), opts.Secret)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err = client.Select(ctx, configgen.DailyGroup, primary.name); err != nil {
		t.Fatal(err)
	}
	daily := openFlow(t, opts.Mixed(), "daily.invalid")
	healthy := openFlow(t, opts.Mixed(), "live.chatgpt.com")
	assertFlow(t, daily, 'A')
	assertFlow(t, healthy, 'A')
	stalled := openFlow(t, opts.Mixed(), "waiting.chatgpt.com")
	primary.offline.Store(true)
	start := time.Now()
	if _, err = stalled.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	waitFor("US-B", "US")
	switched := time.Now()
	select {
	case failed := <-primary.failedAt:
		t.Logf("first failed verification to observed switch %v, upload to switch %v (stall threshold %v)", switched.Sub(failed), switched.Sub(start), stall)
	default:
		t.Fatal("switched on silence without failed verification")
	}
	_ = stalled.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err = stalled.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("stalled stream still active (%v)", err)
	}
	assertFlow(t, healthy, 'A')
	assertFlow(t, daily, 'A')
	assertFlow(t, openFlow(t, opts.Mixed(), "live.chatgpt.com"), 'B')
	manual := time.Now()
	if err = sched.NextInRegion(ctx); err != nil {
		t.Fatal(err)
	}
	afterManual := waitFor("US-C", "US")
	t.Logf("manual switch to observed selector %v", time.Since(manual))
	if until := afterManual.Cooldowns["US-B"]; until.Before(manual.Add(29*time.Minute)) || until.After(time.Now().Add(31*time.Minute)) {
		t.Fatalf("unexpected manual cooldown deadline: %v", until)
	}
	oldManual := openFlow(t, opts.Mixed(), "live.chatgpt.com")
	assertFlow(t, oldManual, 'C')
	if err := sched.Pick(ctx, "US-B"); !errors.Is(err, scheduler.ErrCooldown) {
		t.Fatal("a card click bypassed the cooldown", err)
	}
	if err := sched.Pick(ctx, "US-fake"); !errors.Is(err, scheduler.ErrNoCandidate) {
		t.Fatal("a card click bypassed country verification", err)
	}
	waitFor("US-C", "US")
	if err := sched.Pick(ctx, "SG"); err != nil {
		t.Fatal(err)
	}
	waitFor("SG", "SG")
	assertFlow(t, openFlow(t, opts.Mixed(), "live.chatgpt.com"), 'S')
	assertFlow(t, oldManual, 'C')
	if err := sched.Pick(ctx, "US-C"); err != nil {
		t.Fatal(err)
	}
	waitFor("US-C", "US")
	policy := engine.Defaults()
	policy.LockedRegion = "SG"
	if err = sched.SetPolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	waitFor("SG", "SG")
	if err := sched.Pick(ctx, "US-C"); !errors.Is(err, scheduler.ErrNoCandidate) {
		t.Fatal("a card click bypassed the region lock", err)
	}
	waitFor("SG", "SG")
	assertFlow(t, openFlow(t, opts.Mixed(), "live.chatgpt.com"), 'S')
	assertFlow(t, daily, 'A')
}

func runLive(t *testing.T, ctx context.Context, cancel context.CancelFunc, sched engine.Scheduler) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := sched.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("scheduler failed to shut down")
		}
	})
	return done
}

func TestLiveIdleHeartbeat(t *testing.T) {
	exe := os.Getenv("MIHOMO_EXE")
	if exe == "" {
		t.Skip("set MIHOMO_EXE to run offline integration")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tlsCfg, roots := liveTLS(t)
	edge := &localEdge{country: "US", marker: 'A'}
	standby := &localEdge{country: "US", marker: 'B', delay: 120 * time.Millisecond}
	raw := fmt.Sprintf("proxies:\n  - {name: A, type: http, server: 127.0.0.1, port: %d}\n  - {name: B, type: http, server: 127.0.0.1, port: %d}", edge.serve(t, tlsCfg), standby.serve(t, tlsCfg))
	opts := liveOptions(t)
	core, nodes := localCore(t, ctx, exe, opts, []byte(raw))
	const heartbeat = 200 * time.Millisecond
	sched, err := scheduler.New(core, core.Events(), prober.NewWithRoots(core, roots), nodes, scheduler.Options{
		Policy: engine.Defaults(), Interval: 50 * time.Millisecond, Stall: 5 * time.Second, Heartbeat: heartbeat,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := runLive(t, ctx, cancel, sched)
	await := func(ready func(engine.Status) bool) {
		t.Helper()
		timeout := time.After(3 * time.Second)
		for !ready(sched.Snapshot()) {
			select {
			case <-done:
				t.Fatal("scheduler stopped unexpectedly")
			case <-timeout:
				t.Fatalf("timed out waiting for heartbeat state: %+v", sched.Snapshot())
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	idle := func() {
		t.Helper()
		before := edge.traces.Load() + standby.traces.Load()
		time.Sleep(3 * heartbeat)
		if got := edge.traces.Load() + standby.traces.Load(); got != before {
			t.Fatalf("trace probes during idle: %d -> %d", before, got)
		}
	}
	await(func(s engine.Status) bool { return s.Current == "A" && !s.Active })
	daily := openFlow(t, opts.Mixed(), "daily.invalid")
	assertFlow(t, daily, 'A')
	idle()
	before := edge.traces.Load()
	standbyBefore := standby.traces.Load()
	ai := openFlow(t, opts.Mixed(), "live.chatgpt.com")
	assertFlow(t, ai, 'A')
	await(func(s engine.Status) bool { return s.Active && edge.traces.Load() > before })
	ai.Close()
	if standby.traces.Load() != standbyBefore {
		t.Fatal("heartbeat probed a standby node")
	}
	await(func(s engine.Status) bool { return !s.Active })
	idle()
	assertFlow(t, daily, 'A')
	// A target-only 502 generates consecutive real dial warnings. The heartbeat
	// is asleep. A fresh successful probe must retain this healthy route.
	before = edge.traces.Load()
	for range 2 {
		c := openFlow(t, opts.Mixed(), "dial.chatgpt.com")
		if _, err := c.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	await(func(s engine.Status) bool {
		return edge.traces.Load() > before && s.State == "locked" && s.Current == "A"
	})
	assertFlow(t, openFlow(t, opts.Mixed(), "live.chatgpt.com"), 'A')
	assertFlow(t, daily, 'A')
}
