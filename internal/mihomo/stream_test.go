package mihomo

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func streamController(t *testing.T, path string, frames ...string) *Client {
	t.Helper()
	return controllerForTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != path {
			t.Errorf("unexpected path %q", r.RequestURI)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		upgrader := websocket.Upgrader{}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.Close()
		for _, frame := range frames {
			if err := ws.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
				return
			}
		}
		// Hold open until the client closes its socket or the test times out.
		_ = ws.SetReadDeadline(time.Now().Add(4 * time.Second))
		_, _, _ = ws.ReadMessage()
	})
}

func TestWatchConnections(t *testing.T) {
	c := streamController(t, "/connections?interval=750",
		`{"connections":[{"id":"1","chains":["SG","AI"],"download":123}]}`,
		`{"connections":null}`)
	stop := errors.New("enough snapshots")
	var first []Connection
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := c.WatchConnections(ctx, 750*time.Millisecond, func(live []Connection) error {
		if first == nil {
			if len(live) != 1 || !live[0].OnRoute("AI", "SG") || live[0].Download != 123 {
				t.Fatalf("unexpected snapshot: %+v", live)
			}
			first = live
			return nil
		}
		if len(live) != 0 || first[0].Download != 123 {
			t.Fatal("stale or overwritten snapshot")
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("watch error = %v", err)
	}
}

func TestWatchLogsCancellation(t *testing.T) {
	for _, op := range []string{"cancel", "close"} {
		t.Run(op, func(t *testing.T) {
			c := streamController(t, "/logs?level=info", `{"type":"warning","payload":"i/o timeout"}`)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			seen := make(chan Log, 1)
			done := make(chan error, 1)
			go func() {
				done <- c.WatchLogs(ctx, func(event Log) error { seen <- event; return nil })
			}()
			select {
			case event := <-seen:
				if event.Type != "warning" || event.Payload != "i/o timeout" {
					t.Fatalf("unexpected event %+v", event)
				}
			case err := <-done:
				t.Fatalf("watch ended early: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("no log event")
			}
			if op == "close" {
				c.Close()
			} else {
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancel error = %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("blocked log watch")
			}
		})
	}
}

func TestWatchLogsRejectsLargeFrame(t *testing.T) {
	c := streamController(t, "/logs?level=info", strings.Repeat("a", 65537))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := c.WatchLogs(ctx, func(Log) error { t.Error("oversized event accepted"); return nil })
	if !errors.Is(err, websocket.ErrReadLimit) {
		t.Fatalf("oversized frame error = %v", err)
	}
}

func TestWatchLogsReportsDisconnect(t *testing.T) {
	c := controllerForTest(t, func(w http.ResponseWriter, r *http.Request) {
		ws, err := new(websocket.Upgrader).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		ws.Close()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := c.WatchLogs(ctx, func(Log) error { t.Error("spurious event"); return nil })
	if err == nil || ctx.Err() != nil {
		t.Fatalf("expected immediate disconnect error, got %v", err)
	}
}
