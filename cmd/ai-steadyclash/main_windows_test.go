package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"aisteadyclash/internal/desktop"
	"aisteadyclash/internal/webui"
)

func TestMenuActions(t *testing.T) {
	s := desktop.State{System: true, Running: true, Country: "JP", Current: "test", Phase: "locked"}
	if a := menuAction("system", s); a.Enabled == nil || *a.Enabled {
		t.Fatal("disable")
	}
	if a := menuAction("tun", s); a.Enabled == nil || !*a.Enabled {
		t.Fatal("enable")
	}
	if a := menuAction("region:JP", s); a.Region != "JP" || a.Kind != "region" {
		t.Fatal("lock")
	}
	if a := menuAction("region:", s); a.Region != "" || a.Kind != "region" {
		t.Fatal("auto")
	}
	if u := menuState(s); !u.Ready || !u.System || u.TUN || u.Status != "正常" {
		t.Fatal(u)
	}
}
func TestConsoleLifecycle(t *testing.T) {
	reserved, err := net.Listen("tcp4", webui.Address)
	if err != nil {
		t.Skip("console port in use")
	}
	defer reserved.Close()
	c := console{app: desktop.New(t.TempDir(), "unused", nil)}
	defer c.close()
	if c.start() == nil || c.server != nil {
		t.Fatal("busy port accepted")
	}
	reserved.Close()
	if err = c.start(); err != nil {
		t.Fatal(err)
	}
	if err = c.start(); err != nil {
		t.Fatal("duplicate open", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+webui.Address+"/api/state", nil)
	client := http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	c.close()
	if !errors.Is(c.start(), desktop.ErrStopped) {
		t.Fatal("reopened after close")
	}
	check, err := net.Listen("tcp4", webui.Address)
	if err != nil {
		t.Fatal("leaked port")
	}
	check.Close()
}
