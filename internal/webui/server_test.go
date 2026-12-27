package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aisteadyclash/internal/desktop"
)

type fakeDesktop struct {
	calls []desktop.Action
	err   error
}

func (c *fakeDesktop) Snapshot() desktop.State {
	return desktop.State{Configured: true, SourceKind: "https", Current: "test-node", Country: "JP", MixedPort: 7890}
}

func (c *fakeDesktop) Do(_ context.Context, a desktop.Action) error {
	c.calls = append(c.calls, a)
	if a.Kind == "unknown" {
		return errors.New("不支持该操作")
	}
	return c.err
}

func request(method, path, body, token string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = Address
	r.RemoteAddr = "127.0.0.1:43210"
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if method == http.MethodPost {
		r.Header.Set("Origin", "http://"+Address)
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		r.Header.Set("X-Steady-Token", token)
	}
	return r
}

func serve(t *testing.T, h http.Handler, r *http.Request, code int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != code {
		t.Fatalf("%s %s returned %d, want %d", r.Method, r.URL.Path, w.Code, code)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unsafe caching or cross-origin headers")
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || !json.Valid(w.Body.Bytes()) {
			t.Fatal("expected JSON")
		}
		if strings.Contains(w.Body.String(), "private-test-value") {
			t.Fatal("sensitive input reflected by API")
		}
	}
	return w
}

func stateToken(t *testing.T, h http.Handler) string {
	t.Helper()
	w := serve(t, h, request("GET", "/api/state", "", ""), 200)
	var st struct {
		Token string `json:"token"`
		desktop.State
	}
	if json.Unmarshal(w.Body.Bytes(), &st) != nil || len(st.Token) < 26 || st.Current != "test-node" || st.Country != "JP" || st.SourceKind != "https" {
		t.Fatal("state unavailable or missing session token")
	}
	var fields map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"source", "secret", "probePassword", "controller", "fingerprint"} {
		if _, found := fields[forbidden]; found {
			t.Fatal("private field in status", forbidden)
		}
	}
	return st.Token
}

func TestEmbeddedConsole(t *testing.T) {
	srv := New(&fakeDesktop{})
	if srv.Addr != "127.0.0.1:17890" {
		t.Fatal("unexpected console binding")
	}
	token := stateToken(t, srv.Handler)
	for path, mime := range map[string]string{"/": "text/html", "/app.js": "text/javascript", "/app.css": "text/css"} {
		w := serve(t, srv.Handler, request("GET", path, "", ""), 200)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), mime) || w.Body.Len() == 0 || strings.Contains(w.Body.String(), token) {
			t.Fatal("invalid embedded asset", path)
		}
		if w.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "connect-src 'self'") {
			t.Fatal("missing frame or network policy")
		}
	}
	for _, path := range []string{"/settings.dpapi", "/runtime-config.yaml", "/static/index.html", "/../server.go"} {
		serve(t, srv.Handler, request("GET", path, "", ""), 404)
	}
}

func TestLocalAndCSRFBoundary(t *testing.T) {
	c := &fakeDesktop{}
	h := New(c).Handler
	token := stateToken(t, h)
	other := stateToken(t, New(c).Handler)
	if other == token {
		t.Fatal("token reused between instances")
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Host = "example.invalid:17890" },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:1234" },
		func(r *http.Request) { r.URL.RawQuery = "secret=private-test-value" },
		func(r *http.Request) { r.Header.Set("Origin", "https://example.invalid") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
	} {
		for _, r := range []*http.Request{request("GET", "/api/state", "", ""), request("POST", "/api/action", `{"action":"refresh"}`, token)} {
			mutate(r)
			w := serve(t, h, r, 403)
			if strings.Contains(w.Body.String(), token) {
				t.Fatal("token leaked to unauthorized origin")
			}
		}
	}
	serve(t, h, request("GET", "http://"+Address+"/api/state", "", ""), 403)
	for _, invalid := range []string{"", other, token + "x"} {
		serve(t, h, request("POST", "/api/action", `{"action":"refresh"}`, invalid), 403)
	}
	r := request("POST", "/api/action", `{"action":"refresh"}`, token)
	r.Header.Del("Origin")
	serve(t, h, r, 403)
	if len(c.calls) != 0 {
		t.Fatal("unauthorized action reached desktop")
	}
}

func TestActionDecodingAndErrors(t *testing.T) {
	c := &fakeDesktop{}
	h := New(c).Handler
	token := stateToken(t, h)
	post := func(body string) *http.Request { return request("POST", "/api/action", body, token) }
	serve(t, h, request("GET", "/api/action", "", ""), 405)
	serve(t, h, request("POST", "/api/state", "{}", token), 405)
	r := post(`{"action":"refresh"}`)
	r.Header.Set("Content-Type", "text/plain")
	serve(t, h, r, 415)
	for _, body := range []string{"{", "null", "{}", `{"action":"save","extra":"private-test-value"}`, `{"action":"retry"}{}`,
		`{"action":"save","mixedPort":"7890"}`, `{"action":"save","source":"` + strings.Repeat("a", 49<<10) + `"}`} {
		serve(t, h, post(body), 400)
	}
	if len(c.calls) != 0 {
		t.Fatal("malformed JSON reached desktop")
	}
	serve(t, h, post(`{"action":"save","regions":["JP"],"mixedPort":7890,"source":"https://example.invalid/?token=private-test-value"}`), 200)
	if len(c.calls) != 1 || c.calls[0].Kind != "save" || !strings.Contains(c.calls[0].Source, "private-test-value") {
		t.Fatal("valid settings request not dispatched")
	}
	if stateToken(t, h) != token {
		t.Fatal("token unexpectedly rotated during the session")
	}
	serve(t, h, post(`{"action":"unknown"}`), 422)
	c.err = desktop.ErrBusy
	serve(t, h, post(`{"action":"retry"}`), 409)
	c.err = desktop.ErrStopped
	serve(t, h, post(`{"action":"refresh"}`), 503)
}
