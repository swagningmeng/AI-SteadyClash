package mihomo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

type Log struct {
	Type    string `json:"type"`
	Payload string `json:"payload"`
}

// WatchConnections receives full snapshots, including empty ones. To change
// the interval, cancel this watch and reopen it. Reconnect policy belongs to
// the caller. Callbacks run synchronously and should return promptly.
func (c *Client) WatchConnections(ctx context.Context, interval time.Duration, handle func([]Connection) error) error {
	if interval < time.Millisecond || interval > time.Hour || handle == nil {
		return errors.New("mihomo: expected a 1ms–1h interval and a snapshot handler")
	}
	path := fmt.Sprintf("/connections?interval=%d", interval.Milliseconds())
	return c.watch(ctx, path, maxResponse, 3*interval+2*time.Second, func(frame []byte) error {
		var s snapshot
		if err := json.Unmarshal(frame, &s); err != nil {
			return err
		}
		return handle(s.Connections)
	})
}

// WatchLogs includes successful dials so an idle scheduler can open a snapshot
// watch only when needed. A quiet log stream is healthy.
// Treat payloads as sensitive and avoid writing raw events to disk.
func (c *Client) WatchLogs(ctx context.Context, handle func(Log) error) error {
	if handle == nil {
		return errors.New("mihomo: missing log handler")
	}
	return c.watch(ctx, "/logs?level=info", 64<<10, 0, func(frame []byte) error {
		var l Log
		if err := json.Unmarshal(frame, &l); err != nil {
			return err
		}
		return handle(l)
	})
}

func (c *Client) watch(ctx context.Context, path string, limit int64, timeout time.Duration, handle func([]byte) error) error {
	ctx, cancel := c.requestContext(ctx)
	defer cancel()
	dialer := websocket.Dialer{
		HandshakeTimeout: 3 * time.Second,
		NetDialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
			conn, err := new(net.Dialer).DialContext(dialCtx, network, address)
			if err == nil {
				// This also interrupts a blocked HTTP upgrade before DialContext returns.
				context.AfterFunc(ctx, func() { _ = conn.Close() })
			}
			return conn, err
		},
	}
	ws, resp, err := dialer.DialContext(ctx, "ws://"+c.address+path, http.Header{"Authorization": {c.auth}})
	if err != nil {
		if resp != nil {
			resp.Body.Close()
			return &APIError{StatusCode: resp.StatusCode}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer ws.Close()
	ws.SetReadLimit(limit)
	var buf bytes.Buffer
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if timeout > 0 {
			if err := ws.SetReadDeadline(time.Now().Add(timeout)); err != nil {
				return err
			}
		}
		kind, reader, err := ws.NextReader()
		if err == nil {
			if kind != websocket.TextMessage {
				return errors.New("mihomo: expected a text event")
			}
			buf.Reset()
			_, err = buf.ReadFrom(reader)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if err := handle(buf.Bytes()); err != nil {
			return err
		}
		// Do not pin a large snapshot in the heap once a traffic burst has passed.
		if buf.Cap() > 256<<10 {
			buf = bytes.Buffer{}
		}
	}
}
