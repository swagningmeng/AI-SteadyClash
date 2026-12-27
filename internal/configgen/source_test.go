package configgen

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSourceLocalAndLimits(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "测试 profile.yaml")
	s := Source{Location: file}
	for _, size := range []int{0, 24, MaxSourceBytes, MaxSourceBytes + 1} {
		want := bytes.Repeat([]byte("a"), size)
		if err := os.WriteFile(file, want, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := s.Fetch(t.Context())
		switch {
		case size == 0 && err == nil:
			t.Fatal("accepted empty subscription")
		case size > MaxSourceBytes && !errors.Is(err, errSourceTooLarge):
			t.Fatalf("oversize error = %v", err)
		case size > 0 && size <= MaxSourceBytes && (err != nil || !bytes.Equal(got, want)):
			t.Fatalf("read %d bytes for %d-byte input: %v", len(got), size, err)
		}
	}
	if _, err := (Source{Location: dir}).Fetch(t.Context()); err == nil {
		t.Fatal("accepted a directory")
	}
}

func TestSourceInvalidAndRedacted(t *testing.T) {
	for _, loc := range []string{
		"", " ", filepath.Join(t.TempDir(), "private.yaml"),
		"\\\\server\\share\\private.yaml", "file:///private", "ftp://example.org/private",
		"http://192.0.2.1/private", "http://localhost/private", "https://private@host/",
		"https://host:private", "http://127.0.0.1:65536/?token=private",
	} {
		_, err := (Source{Location: loc}).Fetch(t.Context())
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("invalid location %q returned %v", loc, err)
		}
	}
}

func TestSourceChangedSize(t *testing.T) {
	for _, size := range []int64{2, 4} {
		if _, err := readSource(t.Context(), strings.NewReader("abc"), size); err == nil {
			t.Fatalf("accepted a file that changed length from %d to 3", size)
		}
	}
}

func TestSourceRejectsUntrustedTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("untrusted TLS connection succeeded")
	}))
	defer server.Close()
	if _, err := (Source{Location: server.URL + "?token=private"}).Fetch(t.Context()); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("expected redacted TLS failure, got %v", err)
	}
}

func TestSourceHTTP(t *testing.T) {
	var crossOrigin atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		crossOrigin.Store(true)
	}))
	defer other.Close()
	const yaml = "proxies: []"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			if r.URL.Query().Get("token") != "private" || !strings.Contains(r.UserAgent(), "clash") {
				t.Error("missing token or Clash user agent")
			}
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/ok":
			if r.Referer() != "" {
				t.Error("forwarded subscription URL as Referer")
			}
			io.WriteString(w, yaml)
		case "/cross":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/huge":
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			gz.Write(make([]byte, MaxSourceBytes+1))
			gz.Close()
		default:
			http.Error(w, "private response", http.StatusUnauthorized)
		}
	}))
	defer server.Close()
	for _, route := range []string{"/start", "/cross", "/loop", "/huge", "/unauthorized"} {
		got, err := (Source{Location: server.URL + route + "?token=private"}).Fetch(t.Context())
		switch route {
		case "/start":
			if err != nil || string(got) != yaml {
				t.Errorf("redirect returned %q, %v", got, err)
			}
		case "/huge":
			if !errors.Is(err, errSourceTooLarge) {
				t.Errorf("gzip oversize error = %v", err)
			}
		default:
			if err == nil || strings.Contains(err.Error(), "private") || len(got) != 0 {
				t.Errorf("%s: unexpected error or leaked data: %v", route, err)
			}
		}
	}
	if crossOrigin.Load() {
		t.Fatal("followed cross-origin redirect")
	}
}

func TestSourceCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}))
	defer server.Close()
	if _, err := (Source{Location: server.URL}).Fetch(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestSourceWatch(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "snapshot")
	}))
	defer server.Close()
	s := Source{Location: server.URL}
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	if err := s.Watch(ctx, 0, nil, nil); err != nil || requests.Load() != 0 {
		t.Fatalf("disabled watch returned %v, requests = %d", err, requests.Load())
	}
	var applies, failures int
	err := s.Watch(ctx, time.Millisecond, func(_ context.Context, b []byte) error {
		applies++
		if string(b) != "snapshot" {
			t.Fatal("attempted to apply an error response")
		}
		if applies == 1 {
			return errors.New("validation failed")
		}
		stop()
		return nil
	}, func(error) { failures++ })
	if !errors.Is(err, context.Canceled) || applies != 2 || failures != 2 || requests.Load() != 3 {
		t.Fatalf("watch returned %v, applies = %d, failures = %d, requests = %d", err, applies, failures, requests.Load())
	}
}
