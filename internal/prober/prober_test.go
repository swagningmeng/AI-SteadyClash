package prober

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aisteadyclash/internal/configgen"
)

type routeFunc func(context.Context, configgen.Node, func(*url.URL) error) error

func (r routeFunc) WithProbe(ctx context.Context, n configgen.Node, fn func(*url.URL) error) error {
	return r(ctx, n, fn)
}

func TestParseTrace(t *testing.T) {
	codes := strings.Fields(countries)
	if len(codes) != 249 {
		t.Fatal("ISO list is incomplete")
	}
	for i, code := range codes {
		if (i > 0 && codes[i-1] >= code) || !ValidCountry(code) {
			t.Fatalf("invalid ISO table around %q", code)
		}
	}
	for _, invalid := range []string{"", "ZZ", "UK", "T1", "EU", "XX", "US ", " USA", "us", "JP\n", "1A", "A ", "#A", "UＳ"} {
		if ValidCountry(invalid) {
			t.Errorf("accepted %q", invalid)
		}
	}
	for _, bad := range []string{
		"", "loc=", "LOC=US", "loc=jp\n", "loc=USA", "loc=US \n", "loc=US\nloc=US", "loc=US\nloc=HK",
		"h=example.invalid\nloc=US", "ip=loc=US", "malformed\nloc=TW", "loc=TW\nLOc=JP",
		"<html>\nloc=US\n</html>", "ip=secret\x00\nloc=TW", "loc=XX", "loc=T1", "loc=ZZ", "loc=EU",
	} {
		if _, err := parseTrace([]byte(bad)); !errors.Is(err, errTrace) {
			t.Errorf("accepted invalid trace %q", bad)
		}
	}
	for _, want := range []string{"CN", "HK", "RU", "SG", "MO", "TW", "JP", "US"} {
		body := "fl=abc\r\nh=chatgpt.com\r\nip=192.0.2.1\r\nloc=" + want + "\r\ntls=TLSv1.3\r\n"
		if got, err := parseTrace([]byte(body)); err != nil || got != want {
			t.Fatalf("got %q, err %v; want %q", got, err, want)
		}
	}
}

func TestNoDirectFallbackOrSecretLeaks(t *testing.T) {
	for _, r := range []routeFunc{
		func(context.Context, configgen.Node, func(*url.URL) error) error {
			return errors.New("http://probe:secret@local.invalid")
		},
		func(context.Context, configgen.Node, func(*url.URL) error) error { return nil },
		func(_ context.Context, _ configgen.Node, fn func(*url.URL) error) error { return fn(nil) },
		func(_ context.Context, _ configgen.Node, fn func(*url.URL) error) error {
			return fn(&url.URL{Scheme: "http", Host: "proxy.invalid:443"})
		},
	} {
		result, err := New(r).Check(t.Context(), configgen.Node{})
		if !errors.Is(err, ErrRoute) || result.Reason != ErrRoute.Error() {
			t.Errorf("route error not sanitized: %v", err)
		}
	}
}

const (
	chatHost   = "chatgpt.com"
	googleHost = "generativelanguage.googleapis.com"
)

func certificate(t *testing.T, names ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: names, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}

// The CONNECT proxy always tunnels to our HTTPS test server, never to the
// requested hostname. Even DNS resolution of public endpoints is unnecessary.
func testProber(t *testing.T, handler http.HandlerFunc, domains ...string) *Prober {
	t.Helper()
	if len(domains) == 0 {
		domains = []string{chatHost, googleHost}
	}
	cert, pool := certificate(t, domains...)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Goog-Api-Key") != "" || r.Header.Get("Cookie") != "" {
			t.Error("credentials or query leaked")
		}
		if r.Host != r.TLS.ServerName {
			t.Error("unexpected TLS host")
		}
		switch "https://" + r.Host + r.URL.Path {
		case traceURL:
			if r.Method != "GET" {
				t.Error("bad trace method")
			}
		case faviconURL, homeURL:
			if r.Method != "HEAD" {
				t.Error("favicon body requested")
			}
		case googleURL:
			if r.Method != "GET" || r.Header.Get("Range") != "bytes=0-511" {
				t.Error("unexpected gateway request")
			}
		default:
			t.Error("unexpected destination")
		}
		handler(w, r)
	}))
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	t.Cleanup(upstream.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || (r.Host != chatHost+":443" && r.Host != googleHost+":443") ||
			r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("probe:secret")) {
			t.Error("unexpected or unauthenticated CONNECT")
			w.WriteHeader(407)
			return
		}
		remote, err := net.DialTimeout("tcp", upstream.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Error(err)
			return
		}
		defer remote.Close()
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		_ = remote.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		go func() { _, _ = io.Copy(remote, c); remote.Close() }()
		_, _ = io.Copy(c, remote)
	}))
	t.Cleanup(proxy.Close)
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("probe", "secret")
	return NewWithRoots(routeFunc(func(_ context.Context, _ configgen.Node, fn func(*url.URL) error) error { return fn(u) }), pool)
}

func standard(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/cdn-cgi/trace":
		io.WriteString(w, "ip=192.0.2.1\nh=chatgpt.com\nloc=JP\n")
	case "/favicon.ico":
		w.Header().Set("Content-Type", "image/x-icon")
		w.WriteHeader(200)
	case "/":
		http.NotFound(w, r)
	}
}

func TestFixedHTTPSAndHeartbeat(t *testing.T) {
	var count atomic.Int32
	p := testProber(t, func(w http.ResponseWriter, r *http.Request) { count.Add(1); standard(w, r) })
	n := configgen.Node{Name: "US"}
	got, err := p.Check(t.Context(), n)
	if err != nil || got.Node != n || !got.TraceOK || !got.OpenAIOK || !got.GoogleOK || got.Country != "JP" || got.Reason != "" || got.CheckedAt.IsZero() || got.Latency <= 0 || count.Load() != 3 {
		t.Fatalf("result=%+v err=%v requests=%d", got, err, count.Load())
	}
	country, err := p.Alive(t.Context(), n)
	if err != nil || country != "JP" || count.Load() != 4 {
		t.Fatalf("heartbeat country=%q err=%v requests=%d", country, err, count.Load())
	}
}

func TestMissingIconFallback(t *testing.T) {
	for _, code := range []int{200, 403} {
		var calls atomic.Int32
		p := testProber(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/favicon.ico" {
				http.NotFound(w, r)
				return
			}
			if r.Host == chatHost && r.URL.Path == "/" {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(code)
				return
			}
			standard(w, r)
		})
		r, err := p.Check(t.Context(), configgen.Node{})
		if calls.Load() != 1 || (code == 200 && (err != nil || !r.OpenAIOK || !r.GoogleOK)) || (code == 403 && !errors.Is(err, ErrDenied)) {
			t.Fatalf("fallback %d, got %+v, %v", code, r, err)
		}
	}
}

func TestRejections(t *testing.T) {
	for _, tc := range []struct {
		name, path        string
		status            int
		body              string
		challenge, denied bool
	}{
		{"traceForbidden", "/cdn-cgi/trace", 403, "secret", false, true},
		{"traceChallenge", "/cdn-cgi/trace", 200, "loc=JP", true, true},
		{"traceOversize", "/cdn-cgi/trace", 200, "loc=US\nextra=" + strings.Repeat("x", traceLimit), false, false},
		{"traceSpoof", "/cdn-cgi/trace", 200, "loc=XX\nip=secret", false, false},
		{"redirect", "/favicon.ico", 302, "", false, false},
		{"faviconDenied", "/favicon.ico", 403, "", false, true},
		{"faviconChallenge", "/favicon.ico", 200, "", true, true},
		{"gatewayRegion", "/", 200, "User location is not supported for the API use. secret", false, true},
		{"gatewayDenied", "/", 451, "secret", false, true},
		{"gatewayBlocked404", "/", 404, "access denied", false, true},
		{"gatewayDown", "/", 502, "secret", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testProber(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					standard(w, r)
					return
				}
				if tc.challenge {
					w.Header().Set("Cf-Mitigated", "challenge")
				}
				if tc.status == 302 {
					w.Header().Set("Location", "https://example.invalid/secret")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			got, err := p.Check(t.Context(), configgen.Node{})
			if err == nil || got.Reason == "" || strings.Contains(got.Reason, "secret") || got.GoogleOK || errors.Is(err, ErrDenied) != tc.denied {
				t.Fatalf("result=%+v err=%v", got, err)
			}
			if got.TraceOK != (tc.path != "/cdn-cgi/trace") || got.OpenAIOK != (tc.path == "/") {
				t.Error("misleading partial result")
			}
		})
	}
}

func TestTLSHostnameAndDeadline(t *testing.T) {
	p := testProber(t, standard, "wrong.invalid")
	if _, err := p.Check(t.Context(), configgen.Node{}); !errors.Is(err, errNetwork) {
		t.Fatalf("unexpected TLS error %v", err)
	}
	p = testProber(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := p.Alive(ctx, configgen.Node{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
}

func TestConcurrencyCap(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	entered := make(chan struct{}, configgen.ProbeCount+2)
	p := New(routeFunc(func(ctx context.Context, _ configgen.Node, _ func(*url.URL) error) error {
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}))
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for range configgen.ProbeCount + 2 {
		wg.Go(func() {
			_, err := p.Alive(ctx, configgen.Node{})
			if !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})
	}
	for range configgen.ProbeCount {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("missing concurrency")
		}
	}
	select {
	case <-entered:
		t.Fatal("exceeded concurrency limit")
	case <-time.After(20 * time.Millisecond):
	}
}
