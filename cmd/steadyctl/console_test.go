package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
)

func TestRegionFlags(t *testing.T) {
	p, err := regionPolicy("sg, JP, SG,US", "jP")
	if err != nil || !slices.Equal(p.Regions, []string{"SG", "JP", "US"}) || p.LockedRegion != "JP" || !slices.Equal(p.Denied, engine.Defaults().Denied) {
		t.Fatalf("%+v %v", p, err)
	}
	auto, err := withRegion(p, "auto")
	if err != nil || auto.LockedRegion != "" {
		t.Fatal("auto lock failed")
	}
	for _, v := range []struct{ list, lock string }{{"", ""}, {"US,,JP", ""}, {"ZZ", ""}, {"hk", ""}, {"US,CN", "US"}, {"US", "SG"}, {"US", "HK"}} {
		if _, err := regionPolicy(v.list, v.lock); err == nil {
			t.Fatalf("accepted %+v", v)
		}
	}
}

func TestStatusRedaction(t *testing.T) {
	st := engine.Status{Policy: engine.Defaults(), State: "locked", Active: true, Current: "https://site.invalid/hidden", Country: "SG", LastError: "hidden",
		Candidates: []engine.Result{
			{Node: configgen.Node{Name: "https://site.invalid/hidden"}, TraceOK: true, OpenAIOK: true, GoogleOK: true, Country: "SG", CheckedAt: time.Now()},
			{Node: configgen.Node{Name: "A"}, Country: "HK", TraceOK: true, Reason: "hidden", CheckedAt: time.Now()},
			{Node: configgen.Node{Name: "B"}, Reason: "hidden", CheckedAt: time.Now()},
			{Node: configgen.Node{Name: "C"}},
		}}
	var out strings.Builder
	showStatus(&out, st, true)
	if strings.Contains(out.String(), "hidden") {
		t.Fatal("private data in status")
	}
	for _, s := range []string{"有活跃连接", "loc=SG", "OpenAI 通过", "Google 通过", "loc=HK", "地区不符", "尚未检测", "Google 未测"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("missing %q in %q", s, out.String())
		}
	}
}

type demoScheduler struct {
	st            engine.Status
	next, retries int
	stopped       bool
	fail          error
}

func (d *demoScheduler) Run(ctx context.Context) error {
	defer func() { d.stopped = true }()
	if d.fail != nil {
		return d.fail
	}
	<-ctx.Done()
	return ctx.Err()
}
func (d *demoScheduler) Snapshot() engine.Status { return d.st }
func (d *demoScheduler) SetNodes(context.Context, []configgen.Node) error {
	panic("unexpected node replacement")
}
func (d *demoScheduler) NextInRegion(context.Context) error { d.next++; return nil }
func (d *demoScheduler) Retry(context.Context) error        { d.retries++; return nil }
func (d *demoScheduler) SetPolicy(_ context.Context, p engine.Policy) error {
	d.st.Policy = p
	return nil
}

func TestInteractiveCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, w := io.Pipe()
		defer in.Close()
		defer w.Close()
		var out strings.Builder
		d := &demoScheduler{st: engine.Status{Policy: engine.Defaults()}}
		reloads := 0
		canceled := false
		reload := func(ctx context.Context) error {
			reloads++
			if reloads == 3 {
				<-ctx.Done()
				canceled = true
				return ctx.Err()
			}
			return nil
		}
		done := make(chan error, 1)
		go func() { done <- monitor(t.Context(), d, nil, time.Hour, reload, in, &out) }()
		send := func(text string) {
			t.Helper()
			if _, err := fmt.Fprintln(w, text); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		send("region jp")
		if d.st.Policy.LockedRegion != "JP" {
			t.Fatal("missing lock")
		}
		send("region HK")
		if d.st.Policy.LockedRegion != "JP" {
			t.Fatal("invalid lock replaced old policy")
		}
		send("region auto")
		send("next")
		send("retry")
		send("refresh")
		if d.st.Policy.LockedRegion != "" || d.next != 1 || d.retries != 1 || reloads != 1 {
			t.Fatal("manual command routing")
		}
		time.Sleep(time.Hour + time.Second)
		synctest.Wait()
		if reloads != 2 {
			t.Fatal("periodic subscription update missing")
		}
		send("refresh")
		send("refresh")
		send("status")
		send("nodes")
		send("quit")
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !canceled || !d.stopped || reloads != 3 || !strings.Contains(out.String(), "仍在执行") || !strings.Contains(out.String(), "候选节点") {
			t.Fatalf("failed to drain workers or route output: %s", out.String())
		}
	})
}

func TestUnexpectedExit(t *testing.T) {
	for _, coreExit := range []bool{false, true} {
		d := &demoScheduler{}
		core := make(chan struct{})
		if coreExit {
			close(core)
		} else {
			d.fail = errors.New("hidden")
		}
		err := monitor(t.Context(), d, core, 0, nil, strings.NewReader(""), io.Discard)
		if err == nil || strings.Contains(err.Error(), "hidden") || !d.stopped {
			t.Fatalf("unexpected shutdown result: %v", err)
		}
	}
}
