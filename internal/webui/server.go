// Package webui serves an embedded console on an IPv4 loopback listener.
// Only the three whitelisted assets and two JSON endpoints are public.
package webui

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"aisteadyclash/internal/desktop"
)

//go:embed static
var assets embed.FS

const Address = "127.0.0.1:17890"

type Controls = desktop.Controls
type handler struct {
	control Controls
	token   string
}

func New(c Controls) *http.Server {
	return &http.Server{Addr: Address, Handler: &handler{c, rand.Text() + rand.Text()},
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 120 * time.Second,
		IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8 << 10}
}

func send(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	head := w.Header()
	head.Set("Cache-Control", "no-store")
	head.Set("X-Content-Type-Options", "nosniff")
	head.Set("Referrer-Policy", "no-referrer")
	head.Set("Cross-Origin-Resource-Policy", "same-origin")
	head.Set("X-Frame-Options", "DENY")
	head.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	fail := func(code int, msg string) { send(w, code, map[string]string{"error": msg}) }
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	api := strings.HasPrefix(r.URL.Path, "/api/")
	origin, site := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
	if err != nil || ip != "127.0.0.1" || r.Host != Address || r.URL.IsAbs() || r.URL.RawQuery != "" ||
		(origin != "" && origin != "http://"+Address) || (api && site != "" && site != "same-origin" && site != "none") {
		fail(403, "请使用本机控制台。")
		return
	}
	if r.URL.Path == "/api/action" {
		if r.Method != "POST" {
			fail(405, "需要 POST。")
			return
		}
		if origin != "http://"+Address || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Steady-Token")), []byte(h.token)) != 1 {
			fail(403, "会话已失效，请刷新页面。")
			return
		}
		mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mt != "application/json" {
			fail(415, "需要 JSON 请求。")
			return
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 48<<10))
		d.DisallowUnknownFields()
		var a desktop.Action
		if d.Decode(&a) != nil || d.Decode(new(any)) != io.EOF || a.Kind == "" {
			fail(400, "请求内容无效或过长。")
			return
		}
		if err := h.control.Do(r.Context(), a); err != nil {
			status := http.StatusUnprocessableEntity
			if errors.Is(err, desktop.ErrBusy) {
				status = 409
			}
			if errors.Is(err, desktop.ErrStopped) {
				status = 503
			}
			fail(status, err.Error())
			return
		}
		send(w, 200, map[string]bool{"ok": true})
		return
	}
	if r.Method != "GET" {
		fail(405, "需要 GET。")
		return
	}
	switch r.URL.Path {
	case "/api/state":
		send(w, 200, struct {
			Token string `json:"token"`
			desktop.State
		}{h.token, h.control.Snapshot()})
	case "/", "/app.css", "/app.js":
		path := "static" + r.URL.Path
		switch r.URL.Path {
		case "/":
			path += "index.html"
			head.Set("Content-Type", "text/html; charset=utf-8")
		case "/app.css":
			head.Set("Content-Type", "text/css; charset=utf-8")
		case "/app.js":
			head.Set("Content-Type", "text/javascript; charset=utf-8")
		}
		f, err := assets.Open(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		_, _ = io.Copy(w, f)
	case "/favicon.ico":
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}
