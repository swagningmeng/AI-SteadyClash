// Package prober verifies a single Mihomo outbound using fixed public HTTPS
// endpoints. No credentials or model requests are sent to the remote services.
package prober

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
)

const (
	traceURL    = "https://chatgpt.com/cdn-cgi/trace"
	faviconURL  = "https://chatgpt.com/favicon.ico"
	homeURL     = "https://chatgpt.com/"
	googleURL   = "https://generativelanguage.googleapis.com/"
	timeout     = 4 * time.Second
	traceLimit  = 1024
	googleLimit = 512
)

var (
	// ErrDenied indicates an explicit block or challenge, not a slow connection.
	ErrDenied = errors.New("access denied or challenge")
	// ErrRoute is local; a busy or unavailable controller does not prove a dead node.
	ErrRoute   = errors.New("probe route unavailable")
	errTrace   = errors.New("invalid or ambiguous exit country")
	errNetwork = errors.New("HTTPS connection failed")
	errGateway = errors.New("unexpected gateway response")
	errNoIcon  = errors.New("favicon unavailable")
)

type Prober struct {
	router engine.ProbeRouter
	roots  *x509.CertPool
	slots  chan struct{}
}

var _ engine.Prober = (*Prober)(nil)

func New(router engine.ProbeRouter) *Prober { return NewWithRoots(router, nil) }

// NewWithRoots supports isolated integration tests using a private CA.
// The destination URLs, TLS hostname and certificate verification stay fixed.
func NewWithRoots(router engine.ProbeRouter, roots *x509.CertPool) *Prober {
	return &Prober{router: router, roots: roots, slots: make(chan struct{}, configgen.ProbeCount)}
}

// Check performs sequential requests within one lane and one four-second
// budget. Parallelism is between nodes, never more than five HTTP requests.
func (p *Prober) Check(ctx context.Context, n configgen.Node) (engine.Result, error) {
	return p.probe(ctx, n, true)
}

// Alive makes only the trace request and returns the observed country so the
// scheduler can catch silent exit changes of an otherwise reachable node.
func (p *Prober) Alive(ctx context.Context, n configgen.Node) (string, error) {
	r, err := p.probe(ctx, n, false)
	return r.Country, err
}

func (p *Prober) probe(ctx context.Context, n configgen.Node, full bool) (engine.Result, error) {
	r := engine.Result{Node: n}
	err := p.withTransport(ctx, n, func(ctx context.Context, tr *http.Transport) error {
		start := time.Now()
		defer func() { r.Latency = time.Since(start) }()
		trace, err := request(ctx, tr, http.MethodGet, traceURL)
		if err != nil {
			return fmt.Errorf("trace: %w", err)
		}
		if r.Country, err = parseTrace(trace); err != nil {
			return err
		}
		r.TraceOK = true
		if !full {
			return nil
		}
		_, err = request(ctx, tr, http.MethodHead, faviconURL)
		// Some frontends no longer serve /favicon.ico. A missing resource
		// is not an access denial. Never follow a supplied redirect.
		if errors.Is(err, errNoIcon) {
			_, err = request(ctx, tr, http.MethodHead, homeURL)
		}
		if err != nil {
			return fmt.Errorf("ChatGPT headers: %w", err)
		}
		r.OpenAIOK = true
		if _, err = request(ctx, tr, http.MethodGet, googleURL); err != nil {
			return fmt.Errorf("Google: %w", err)
		}
		r.GoogleOK = true
		return nil
	})
	r.CheckedAt = time.Now()
	if err != nil {
		r.Reason = err.Error()
	}
	return r, err
}

func (p *Prober) withTransport(ctx context.Context, n configgen.Node, run func(context.Context, *http.Transport) error) error {
	if p == nil || p.router == nil || p.slots == nil {
		return ErrRoute
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var called bool
	var probeErr error
	err := p.router.WithProbe(ctx, n, func(proxy *url.URL) error {
		if proxy == nil || proxy.Scheme != "http" || proxy.Opaque != "" {
			return ErrRoute
		}
		addr, err := netip.ParseAddrPort(proxy.Host)
		if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
			return ErrRoute
		}
		// A fresh transport per lease prevents reusing a tunnel after the lane
		// has been reassigned to another node. Never inherit HTTP(S)_PROXY.
		tr := &http.Transport{
			Proxy:               http.ProxyURL(proxy),
			DialContext:         (&net.Dialer{Timeout: timeout}).DialContext,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: p.roots},
			TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout,
			MaxResponseHeaderBytes: 32 << 10, ForceAttemptHTTP2: true,
			DisableCompression: true, MaxConnsPerHost: 1, MaxIdleConns: 2,
		}
		defer tr.CloseIdleConnections()
		called = true
		probeErr = run(ctx, tr)
		return probeErr
	})
	// Do not leak controller response bodies, URLs or local proxy credentials.
	if !called && ctx.Err() == context.DeadlineExceeded {
		// A congested local selector cannot establish that an exit is faulty.
		return ErrRoute
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !called || (err != nil && probeErr == nil) {
		return ErrRoute
	}
	return probeErr
}

// RoundTrip handles exactly one destination, with no redirect or cookie jar.
func request(ctx context.Context, tr *http.Transport, method, target string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, errGateway
	}
	req.Header.Set("User-Agent", "AI-SteadyClash/1")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Accept-Encoding", "identity")
	if target == googleURL {
		req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", googleLimit-1))
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, errNetwork
	}
	defer resp.Body.Close()
	if strings.EqualFold(resp.Header.Get("Cf-Mitigated"), "challenge") ||
		resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnavailableForLegalReasons {
		return nil, ErrDenied
	}
	code := resp.StatusCode
	if target == faviconURL && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) {
		return nil, errNoIcon
	}
	if code != http.StatusOK && !(target == googleURL && (code == http.StatusNotFound || code == http.StatusNoContent || code == http.StatusPartialContent)) {
		return nil, fmt.Errorf("unexpected HTTP %d", code)
	}
	html := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html")
	if target == homeURL {
		return nil, nil
	}
	if target == faviconURL {
		if html {
			return nil, errGateway
		}
		return nil, nil
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return nil, errGateway
	}
	if target == traceURL {
		if html || resp.ContentLength > traceLimit {
			return nil, errTrace
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, traceLimit+1))
		if err != nil {
			return nil, errNetwork
		}
		if len(b) > traceLimit {
			return nil, errTrace
		}
		return b, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, googleLimit))
	if err != nil {
		return nil, errNetwork
	}
	if restricted(b) {
		return nil, ErrDenied
	}
	// The standard root 404 can be HTML. A 200 HTML login or challenge page
	// is not a positive handshake signal for this API host.
	if html && code != http.StatusNotFound {
		return nil, errGateway
	}
	return nil, nil
}

func restricted(b []byte) bool {
	b = bytes.ToLower(b)
	for _, term := range []string{
		"location is not supported", "location not supported", "unsupported location", "user_location_unsupported",
		"not available in your", "not supported in your", "unsupported country", "country not supported",
		"access denied", "forbidden", "permission_denied", "not available in this region",
		"region is not supported", "restricted region", "region not supported", "unsupported region", "geo-blocked",
		"country is not supported", "restricted country", "not available in this country", "unavailable for legal reasons",
		"地区不受支持", "地区不可用", "所在地区", "所在国家", "无法在您", "存取遭拒", "地區不支援", "所在地區",
	} {
		if bytes.Contains(b, []byte(term)) {
			return true
		}
	}
	return false
}
