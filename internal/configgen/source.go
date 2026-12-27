package configgen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
)

// MaxSourceBytes applies after HTTP decompression and to local files alike.
const MaxSourceBytes = 4 << 20

// Source contains a secret-bearing subscription URL or a local configuration path.
// Do not log Location, the raw YAML, or network errors that may include the URL.
type Source struct {
	Location string
}

var errSourceTooLarge = errors.New("subscription exceeds 4 MiB")

// Fetch performs one manual refresh. It does not modify the active configuration.
func (s Source) Fetch(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	location := strings.TrimSpace(s.Location)
	if location == "" {
		return nil, errors.New("empty subscription location")
	}
	if !strings.Contains(location, "://") {
		return readLocal(ctx, location)
	}
	u, err := url.Parse(location)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("invalid subscription URL")
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && ip.IsLoopback()) {
		return nil, errors.New("subscription requires HTTPS or a numeric HTTP loopback address")
	}
	return fetchRemote(ctx, u)
}

func readLocal(ctx context.Context, path string) ([]byte, error) {
	// Reject Windows UNC shares and device namespaces before attempting to open them.
	if strings.HasPrefix(strings.ReplaceAll(path, "\\", "/"), "//") {
		return nil, errors.New("subscription must be a local file")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("subscription file unavailable or not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open subscription file")
	}
	defer f.Close()
	return readSource(ctx, f, info.Size())
}

func fetchRemote(ctx context.Context, u *url.URL) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("cannot create subscription request")
	}
	req.Header.Set("User-Agent", "clash.meta/AI-SteadyClash")
	req.Header.Set("Accept", "application/yaml, text/yaml, text/plain, */*")

	// A dedicated direct transport avoids inheriting a stale local proxy during startup.
	transport := &http.Transport{
		DialContext:            (&net.Dialer{Timeout: 8 * time.Second}).DialContext,
		TLSHandshakeTimeout:    8 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		ForceAttemptHTTP2:      true,
	}
	defer transport.CloseIdleConnections()
	client := http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) > 3 || next.URL.User != nil || next.URL.Scheme != u.Scheme ||
				!strings.EqualFold(next.URL.Host, u.Host) {
				return http.ErrUseLastResponse
			}
			next.Header.Del("Referer")
			return nil
		},
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, sourceError(ctx, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("subscription returned HTTP %d", res.StatusCode)
	}
	return readSource(ctx, res.Body, res.ContentLength)
}

func readSource(ctx context.Context, r io.Reader, size int64) ([]byte, error) {
	if size > MaxSourceBytes {
		return nil, errSourceTooLarge
	}
	var data []byte
	if size >= 0 {
		// One allocation for known sizes. Reject a file that changed length
		// during the read instead of committing a truncated node list.
		data = make([]byte, size+1)
		n, err := io.ReadFull(r, data)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return nil, sourceError(ctx, err)
		}
		if int64(n) != size {
			return nil, errors.New("subscription size changed during read")
		}
		data = data[:n]
	} else {
		var err error
		data, err = io.ReadAll(io.LimitReader(r, MaxSourceBytes+1))
		if err != nil {
			return nil, sourceError(ctx, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(data) > MaxSourceBytes {
		return nil, errSourceTooLarge
	}
	if len(data) == 0 {
		return nil, errors.New("empty subscription")
	}
	return data, nil
}

func sourceError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return errors.New("subscription request or read failed")
}

// Watch starts after one interval. Zero disables periodic requests. Call Fetch
// separately at startup or on demand. A new interval begins after each apply,
// so slow updates never overlap. The caller owns validation and atomic activation.
func (s Source) Watch(ctx context.Context, interval time.Duration, apply func(context.Context, []byte) error, onError func(error)) error {
	if interval == 0 {
		return nil
	}
	if interval < 0 || apply == nil {
		return errors.New("subscription watch requires a positive interval and an apply callback")
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			data, err := s.Fetch(ctx)
			if err == nil {
				err = apply(ctx, data)
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil && onError != nil {
				onError(err)
			}
			timer.Reset(interval)
		}
	}
}
