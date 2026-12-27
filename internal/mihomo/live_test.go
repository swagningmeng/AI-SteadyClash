package mihomo_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/mihomo"
	"go.yaml.in/yaml/v3"
)

// The mock terminates CONNECT locally. It never resolves or dials the target.
// Every byte through the tunnel receives the marker of the chosen outbound.
func localOutbound(t *testing.T, marker byte) int {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("invalid CONNECT or leaked inbound credential")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
		if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			return
		}
		for {
			if _, err := rw.ReadByte(); err != nil {
				return
			}
			if _, err := conn.Write([]byte{marker}); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server.Listener.Addr().(*net.TCPAddr).Port
}

func liveOptions(t *testing.T) configgen.Options {
	t.Helper()
	o := configgen.Defaults()
	o.ManualDaily = true
	o.Mode = configgen.System
	const count = 2 + configgen.ProbeCount
	for range 50 {
		base := 18000 + rand.IntN(29000)
		var listeners []net.Listener
		for i := range count {
			l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", base+i))
			if err != nil {
				break
			}
			listeners = append(listeners, l)
		}
		for _, l := range listeners {
			l.Close()
		}
		if len(listeners) == count {
			o.ControllerPort, o.MixedPort, o.ProbeBase = base, base+1, base+2
			return o
		}
	}
	t.Fatal("unable to allocate a block of loopback ports")
	return o
}

func startLiveCore(t *testing.T, ctx context.Context, exe string, opts configgen.Options) *mihomo.Client {
	t.Helper()
	raw := fmt.Sprintf(`proxies:
  - {name: A, type: http, server: 127.0.0.1, port: %d}
  - {name: B, type: http, server: 127.0.0.1, port: %d}
`, localOutbound(t, 'A'), localOutbound(t, 'B'))
	cfg, err := configgen.Compile([]byte(raw), opts)
	if err != nil {
		t.Fatal(err)
	}
	// Keep generated policy intact but isolate DNS, even if a future core
	// starts resolving CONNECT targets before forwarding them to HTTP proxies.
	var doc map[string]any
	if err := yaml.Unmarshal(cfg.YAML, &doc); err != nil {
		t.Fatal(err)
	}
	local := []string{"127.0.0.1:9"}
	doc["dns"] = map[string]any{"enable": true, "nameserver": local, "default-nameserver": local}
	cfg.YAML, err = yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	core := &mihomo.Process{Executable: exe, Dir: t.TempDir()}
	path, err := cfg.Stage(ctx, core.Dir, core)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.Start(ctx, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := core.Stop(); err != nil {
			t.Error(err)
		}
	})
	client, err := mihomo.NewClient(opts.Controller(), opts.Secret)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	for {
		current, err := client.Current(ctx, configgen.AIGroup)
		if err == nil {
			if current != configgen.Blocked {
				t.Fatalf("cold start selected %q", current)
			}
			return client
		}
		select {
		case <-core.Done():
			t.Fatalf("sidecar stopped: %v", core.Wait())
		case <-ctx.Done():
			t.Fatalf("controller not ready: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

type tunnel struct {
	net.Conn
	reader *bufio.Reader
}

func openTunnel(t *testing.T, address, password, host string, status int) tunnel {
	t.Helper()
	c, err := net.DialTimeout("tcp4", address, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	auth := ""
	if password != "" {
		auth = "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("probe:"+password)) + "\r\n"
	}
	if _, err := fmt.Fprintf(c, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n%s\r\n", host, host, auth); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(c)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status {
		t.Fatalf("CONNECT to %s returned %d, expected %d", address, resp.StatusCode, status)
	}
	return tunnel{c, reader}
}

func (c tunnel) check(t *testing.T, marker byte) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if got, err := c.reader.ReadByte(); err != nil || got != marker {
		t.Fatalf("tunnel through %s returned %q, expected %q (%v)", c.RemoteAddr(), got, marker, err)
	}
}

func TestLiveCoreIsolation(t *testing.T) {
	exe := os.Getenv("MIHOMO_EXE")
	if exe == "" {
		t.Skip("set MIHOMO_EXE to run the loopback-only sidecar test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	o := liveOptions(t)
	client := startLiveCore(t, ctx, exe, o)
	selectNode := func(group, node string) {
		t.Helper()
		if err := client.Select(ctx, group, node); err != nil {
			t.Fatal(err)
		}
	}
	observed := errors.New("observed")
	logResult := make(chan error, 1)
	go func() {
		logResult <- client.WatchLogs(ctx, func(event mihomo.Log) error {
			if event.Type == "info" && strings.Contains(event.Payload, configgen.AIGroup) {
				return observed
			}
			return nil
		})
	}()

	const ai = "offline.chatgpt.com"
	markers := [configgen.ProbeCount]byte{'B', 'A', 'B', 'A', 'B'}
	selectNode(configgen.AIGroup, "A")
	selectNode(configgen.DailyGroup, "A")
	lanes := o.Lanes()
	openTunnel(t, lanes[0].Address, "", ai, http.StatusProxyAuthRequired)
	// Set all selectors before opening any tunnel to detect shared state.
	for i, lane := range lanes {
		selectNode(lane.Group, string(markers[i]))
	}
	var probes []tunnel
	for i, lane := range lanes {
		p := openTunnel(t, lane.Address, lane.Password, ai, http.StatusOK)
		p.check(t, markers[i])
		probes = append(probes, p)
	}
	if got, err := client.Current(ctx, configgen.AIGroup); err != nil || got != "A" {
		t.Fatalf("probe changed AI selection to %q (%v)", got, err)
	}
	daily := openTunnel(t, o.Mixed(), "", "daily.invalid", http.StatusOK)
	daily.check(t, 'A')
	old := openTunnel(t, o.Mixed(), "", ai, http.StatusOK)
	old.check(t, 'A')
	var oldID string
	err := client.WatchConnections(ctx, time.Second, func(live []mihomo.Connection) error {
		for _, c := range live {
			if c.OnRoute(configgen.AIGroup, "A") {
				if oldID != "" {
					return errors.New("multiple tunnels unexpectedly routed through AI")
				}
				oldID = c.ID
			}
		}
		if oldID == "" {
			return fmt.Errorf("AI route missing from snapshot: %+v", live)
		}
		return observed
	})
	if !errors.Is(err, observed) {
		t.Fatal(err)
	}
	selectNode(configgen.AIGroup, "B")
	next := openTunnel(t, o.Mixed(), "", ai, http.StatusOK)
	next.check(t, 'B')
	old.check(t, 'A')
	if err := client.CloseConnection(ctx, oldID); err != nil {
		t.Fatal(err)
	}
	_ = old.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := old.reader.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("old AI tunnel still open: %v", err)
	}
	next.check(t, 'B')
	daily.check(t, 'A')
	for i, probe := range probes {
		probe.check(t, markers[i])
	}
	live, err := client.Connections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{configgen.DailyGroup: "A", configgen.AIGroup: "B"}
	for i, lane := range lanes {
		want[lane.Group] = string(markers[i])
	}
	for _, c := range live {
		if c.ID == oldID {
			t.Fatal("deleted tracker still present")
		}
		for group, node := range want {
			if c.OnRoute(group, node) {
				delete(want, group)
			}
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing routes after deletion: %v, active: %+v", want, live)
	}
	if err := <-logResult; !errors.Is(err, observed) {
		t.Fatalf("missing AI log event: %v", err)
	}
}
