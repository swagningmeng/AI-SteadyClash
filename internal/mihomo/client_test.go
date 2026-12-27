package mihomo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	testGroup = "AI-稳流锁区组 / +?#"
	testNode  = "🇺🇸 West / \"02\""
	testID    = "d72757b4-276b-434b-a72e-082bc9e2873d"
)

func controllerForTest(t *testing.T, handle http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" || strings.Contains(r.RequestURI, "test-token") {
			t.Error("expected authentication only in a Bearer header")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handle(w, r)
	}))
	t.Cleanup(server.Close)
	c, err := NewClient(server.Listener.Addr().String(), "test-token")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestClientController(t *testing.T) {
	file := filepath.Join(t.TempDir(), "本地 配置.yaml")
	var mutations atomic.Int32
	c := controllerForTest(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.Method + " " + r.RequestURI
		switch path {
		case "GET /version":
			io.WriteString(w, `{"version":"v1.19.36","meta":true}`)
			return
		case "GET /proxies/" + url.PathEscape(testGroup):
			json.NewEncoder(w).Encode(map[string]string{"now": testNode})
			return
		case "PUT /proxies/" + url.PathEscape(testGroup), "PUT /configs?force=true":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 ||
				r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("malformed request: %v", err)
			}
			if r.URL.Path == "/configs" {
				if body["path"] != file {
					t.Errorf("config path %q", body["path"])
				}
			} else if body["name"] != testNode {
				t.Errorf("selection %q", body["name"])
			}
		case "GET /connections":
			io.WriteString(w, `{"connections":[{"id":"`+testID+`","chains":["US","AI"],"metadata":{"host":"ignored"},"upload":15,"download":5000000000}]}`)
			return
		case "PATCH /configs":
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != `{"tun":{"enable":false}}` {
				t.Errorf("unexpected TUN cleanup request %q, %v", data, err)
			}
		case "DELETE /connections/" + testID:
		default:
			t.Errorf("unexpected API call %q", path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mutations.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	ctx := t.Context()
	if got, err := c.Version(ctx); err != nil || got != "v1.19.36" {
		t.Fatalf("version = %q, %v", got, err)
	}
	if err := c.Select(ctx, testGroup, testNode); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Current(ctx, testGroup); err != nil || got != testNode {
		t.Fatalf("current = %q, %v", got, err)
	}
	if err := c.Reload(ctx, file); err != nil {
		t.Fatal(err)
	}
	live, err := c.Connections(ctx)
	if err != nil || len(live) != 1 || live[0].ID != testID || !live[0].OnRoute("AI", "US") ||
		live[0].Upload != 15 || live[0].Download != 5000000000 {
		t.Fatalf("live = %+v, %v", live, err)
	}
	if err := c.CloseConnection(ctx, live[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := c.DisableTUN(ctx); err != nil {
		t.Fatal(err)
	}
	if mutations.Load() != 4 {
		t.Fatal("missed a mutation")
	}
}

func TestClientRejectsInvalidRequests(t *testing.T) {
	for _, addr := range []string{"localhost:8080", "127.0.0.2:8090", "0.0.0.0:9090", "127.0.0.1:0", "127.0.0.1:1/path", "127.0.0.1"} {
		if _, err := NewClient(addr, "token"); err == nil {
			t.Errorf("accepted address %q", addr)
		}
	}
	for _, secret := range []string{"", " ", "key\r\nfoo"} {
		if _, err := NewClient("127.0.0.1:9090", secret); err == nil {
			t.Errorf("accepted invalid credentials")
		}
	}
	c := controllerForTest(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected network request") })
	ctx := t.Context()
	for _, id := range []string{"", "/", ".", "..", "%2F", "../", testID + "/..", testID + "\n", "?"} {
		if err := c.CloseConnection(ctx, id); err == nil {
			t.Errorf("accepted ID %q", id)
		}
	}
	if c.Reload(ctx, "relative.yaml") == nil || c.Select(ctx, "..", testNode) == nil || c.Select(ctx, testGroup, "") == nil {
		t.Fatal("accepted invalid request")
	}
	c.Close()
	if _, err := c.Version(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed client error = %v", err)
	}
}

func TestConnectionOnRouteIsExact(t *testing.T) {
	for _, chains := range [][]string{nil, {"old"}, {"old", "AI-fallback"}, {"old-1", "AI"},
		{"old", "Daily"}, {"old", "AI", "Other"}, {"AI", "old"}, {"old", "new", "AI"}} {
		if (Connection{Chains: chains}).OnRoute("AI", "old") {
			t.Errorf("misidentified chain %q", chains)
		}
	}
}

func TestClientDoesNotFollowRedirectOrEchoBody(t *testing.T) {
	c := controllerForTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			t.Error("redirect was followed")
		}
		w.Header().Set("Location", "/other")
		http.Error(w, "sensitive credentials", http.StatusTemporaryRedirect)
	})
	_, err := c.Version(t.Context())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTemporaryRedirect || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unexpected redirect handling: %v", err)
	}
}
