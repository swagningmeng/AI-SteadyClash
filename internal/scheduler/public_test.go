package scheduler_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"aisteadyclash/internal/prober"
)

// TestPublicProbeViaMihomo sends real public, unauthenticated HTTPS probes.
// The ephemeral CONNECT relay forwards opaque TLS. No certificate is installed,
// no subscription is read, and the observed location is the host's own egress.
func TestPublicProbeViaMihomo(t *testing.T) {
	exe := os.Getenv("MIHOMO_EXE")
	if os.Getenv("AI_STEADY_PUBLIC_TEST") != "1" || exe == "" {
		t.Skip("set both AI_STEADY_PUBLIC_TEST=1 and MIHOMO_EXE for real public HTTPS probes")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Restrict even local callers to this invocation and two exact authorities.
	token := rand.Text()
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("check:"+token))
	var openAI, google atomic.Bool
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") != auth || r.URL.Host != r.Host {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var seen *atomic.Bool
		switch r.Host {
		case "chatgpt.com:443":
			seen = &openAI
		case "generativelanguage.googleapis.com:443":
			seen = &google
		default:
			w.WriteHeader(http.StatusForbidden)
			return
		}
		peer, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp", r.Host)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer peer.Close()
		local, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer local.Close()
		seen.Store(true)
		deadline := time.Now().Add(5 * time.Second)
		_ = local.SetDeadline(deadline)
		_ = peer.SetDeadline(deadline)
		if _, err = io.WriteString(local, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			return
		}
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(peer, rw.Reader)
			_ = peer.Close()
			close(done)
		}()
		_, _ = io.Copy(local, peer)
		_ = local.Close()
		<-done
	}))
	t.Cleanup(relay.Close)
	port := relay.Listener.Addr().(*net.TCPAddr).Port
	raw := fmt.Sprintf("proxies: [{name: public, type: http, server: 127.0.0.1, port: %d, username: check, password: %q}]", port, token)
	core, nodes := localCore(t, ctx, exe, liveOptions(t), []byte(raw))
	result, err := prober.New(core).Check(ctx, nodes[0])
	t.Logf("loc=%s trace=%t openai=%t google=%t elapsed=%v", result.Country, result.TraceOK, result.OpenAIOK, result.GoogleOK, result.Latency)
	if err != nil {
		t.Fatalf("public probe failed: %s", result.Reason)
	}
	if !openAI.Load() || !google.Load() || !result.TraceOK || !result.OpenAIOK || !result.GoogleOK || !prober.ValidCountry(result.Country) {
		t.Fatal("public probe did not verify both destinations through the local relay")
	}
}
