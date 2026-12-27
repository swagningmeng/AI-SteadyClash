package scheduler

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/mihomo"
)

func observedFlow(id, node, group string, up, down int64) mihomo.Connection {
	return mihomo.Connection{ID: id, Chains: []string{node, group}, Upload: up, Download: down}
}

func TestUnansweredUpload(t *testing.T) {
	tracker := traffic{node: "A"}
	now := time.Unix(100, 0)
	frame := []mihomo.Connection{
		observedFlow("thinking", "A", configgen.AIGroup, 32, 1),
		observedFlow("not-started", "A", configgen.AIGroup, 0, 0),
		observedFlow("daily", "A", configgen.DailyGroup, 1, 0),
		observedFlow("probe", "A", configgen.ProbeGroup, 1, 0),
		observedFlow("former", "B", configgen.AIGroup, 1, 0),
	}
	sample := func(wantChanged, wantAlert bool) {
		t.Helper()
		changed, alert := tracker.sample(frame, now, time.Minute)
		if changed != wantChanged || alert != wantAlert {
			t.Fatalf("changed=%v alert=%v, wanted %v/%v", changed, alert, wantChanged, wantAlert)
		}
	}
	sample(true, false)
	now = now.Add(30 * time.Minute)
	sample(false, false)
	frame[0].Upload++
	sample(false, false)
	now = now.Add(59 * time.Second)
	sample(false, false)
	frame[0].Download++
	frame[1].Upload++
	sample(false, false)
	now = now.Add(time.Minute)
	sample(true, true)
	if ids := tracker.suspects(); len(ids) != 1 || ids[0] != "not-started" {
		t.Fatalf("unrelated IDs marked stalled: %v", ids)
	}
	now = now.Add(time.Minute)
	sample(false, false) // at most once per unanswered request
	frame[1].Download++
	sample(true, false)
	if len(tracker.suspects()) > 0 {
		t.Fatal("recovered connection still marked stalled")
	}
	frame = frame[2:]
	sample(true, false)
	if len(tracker.flows) != 0 {
		t.Fatal("inactive connections retained")
	}
}

func TestDialAttributionAndDamping(t *testing.T) {
	now := time.Unix(100, 0)
	tracker := traffic{node: "US [1]"}
	route := configgen.AIGroup + "[US [1]]"
	good := mihomo.Log{Type: "info", Payload: "[TCP] src --> dst match DomainSuffix(chatgpt.com) using " + route}
	bad := mihomo.Log{Type: "warning", Payload: "[TCP] dial " + configgen.AIGroup + " (match DomainSuffix/chatgpt.com) src --> dst error: i/o timeout"}
	for _, line := range []string{
		"[TCP] dial " + configgen.ProbeGroup + " (match …) src --> dst error: EOF",
		"[TCP] dial " + configgen.DailyGroup + " src --> dst error: US [1] i/o timeout",
		"[TCP] dial " + configgen.AIGroup + "[Other] src --> dst error: connection reset",
		"[TCP] dial US [1]-B src --> dst error: connection reset",
		"[TCP] dial US [1] backup (match Domain/foo) src --> dst error: connection reset",
		"[TCP] dial " + configgen.ProbeGroup + " src --> dst error: using " + route + " i/o timeout",
		"[TCP] src --> dst using " + configgen.DailyGroup + "[US [1]]",
		"[TCP] src --> dst using " + configgen.AIGroup + "[Other]",
	} {
		for range 2 {
			if wake, signal := tracker.log(mihomo.Log{Type: "warning", Payload: line}, now); wake || signal {
				t.Fatalf("unrelated warning: %s", line)
			}
			if wake, signal := tracker.log(mihomo.Log{Type: "info", Payload: line}, now); wake || signal {
				t.Fatalf("unrelated info: %s", line)
			}
		}
	}
	if _, fault := tracker.log(bad, now); fault {
		t.Fatal("single error")
	}
	now = now.Add(11 * time.Second)
	if _, fault := tracker.log(bad, now); fault {
		t.Fatal("unrelated errors accumulated")
	}
	if wake, fault := tracker.log(good, now); !wake || fault {
		t.Fatal("missing successful dial")
	}
	if _, fault := tracker.log(bad, now); fault {
		t.Fatal("successful dial did not reset failures")
	}
	if _, fault := tracker.log(mihomo.Log{Type: "error", Payload: "[TCP] forward US [1]: connection reset by peer"}, now); !fault {
		t.Fatal("second failure missed")
	}
	for range 10 {
		if _, fault := tracker.log(bad, now); fault {
			t.Fatal("unbounded alert storm")
		}
	}
	now = now.Add(3 * time.Second)
	if _, fault := tracker.log(bad, now); fault {
		t.Fatal("stale warning after debounce")
	}
	if _, fault := tracker.log(mihomo.Log{Type: "warning", Payload: "[TCP] relay " + route + ": EOF"}, now); !fault {
		t.Fatal("EOF ignored")
	}
}

// No real time, network, mock ticker, or reliance on goroutine scheduling.
type fakeTelemetry struct {
	starts, stops, requests, logStarts int
	initial                            []mihomo.Connection
	logs                               chan mihomo.Log
	frames                             chan []mihomo.Connection
}

func (f *fakeTelemetry) WatchLogs(ctx context.Context, handle func(mihomo.Log) error) error {
	f.logStarts++
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case l := <-f.logs:
			if l.Type == "disconnect" {
				return errors.New("test disconnect")
			}
			if err := handle(l); err != nil {
				return err
			}
		}
	}
}
func (f *fakeTelemetry) WatchConnections(ctx context.Context, _ time.Duration, handle func([]mihomo.Connection) error) error {
	f.starts++
	defer func() { f.stops++ }()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case c := <-f.frames:
			if c == nil {
				return errors.New("test disconnect")
			}
			if err := handle(c); err != nil {
				return err
			}
		}
	}
}
func (f *fakeTelemetry) Connections(context.Context) ([]mihomo.Connection, error) {
	f.requests++
	return f.initial, nil
}

func TestObservationSleepsAndResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		feed := &fakeTelemetry{logs: make(chan mihomo.Log), frames: make(chan []mihomo.Connection)}
		changes := make(chan string)
		output := make(chan observation, 8)
		go observe(ctx, feed, changes, output, time.Second, 10*time.Second)
		changes <- "A"
		time.Sleep(time.Minute)
		synctest.Wait()
		if feed.requests != 1 || feed.starts != 0 || feed.logStarts != 1 {
			t.Fatal("expected one startup snapshot, then no polling")
		}
		feed.logs <- mihomo.Log{Type: "info", Payload: "[TCP] src --> dst using " + configgen.AIGroup + "[A]"}
		feed.frames <- []mihomo.Connection{}
		flow := []mihomo.Connection{observedFlow("one", "A", configgen.AIGroup, 5, 0)}
		feed.frames <- flow
		if got := <-output; !got.Active || got.Node != "A" || got.Fault {
			t.Fatalf("missing activity: %+v", got)
		}
		feed.frames <- nil
		time.Sleep(11 * time.Second)
		feed.frames <- flow
		if got := <-output; !got.Active || !got.Fault || got.LogFailure || len(got.Stalled) != 1 || got.Stalled[0] != "one" || len(got.Downloads) != 1 || got.Downloads["one"] != 0 {
			t.Fatalf("stall missed: %+v", got)
		}
		feed.frames <- []mihomo.Connection{observedFlow("one", "A", configgen.AIGroup, 5, 10)}
		if got := <-output; !got.Active || len(got.Stalled) > 0 || got.Fault {
			t.Fatalf("recovered stream: %+v", got)
		}
		feed.frames <- []mihomo.Connection{}
		if got := <-output; got.Active || got.Fault {
			t.Fatal("missing idle transition")
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if feed.requests != 1 || feed.starts != 2 || feed.stops != 2 {
			t.Fatalf("idle or reconnect mismatch: %+v", feed)
		}
		feed.initial = flow
		feed.logs <- mihomo.Log{Type: "disconnect"}
		time.Sleep(time.Second)
		if got := <-output; !got.Active || got.Node != "A" {
			t.Fatalf("missed activity during log outage: %+v", got)
		}
		synctest.Wait()
		if feed.logStarts != 2 || feed.requests != 2 || feed.starts != 3 {
			t.Fatal("logs did not reconnect and reconcile")
		}
		feed.initial = []mihomo.Connection{observedFlow("two", "B", configgen.AIGroup, 0, 0)}
		changes <- "B"
		time.Sleep(time.Second)
		if got := <-output; !got.Active || got.Node != "B" || len(got.Stalled) > 0 {
			t.Fatalf("bad new route: %+v", got)
		}
		for range 2 {
			feed.logs <- mihomo.Log{Type: "warning", Payload: "[TCP] dial " + configgen.AIGroup + " src --> dst error: connection reset by peer"}
		}
		if got := <-output; !got.Active || !got.Fault || !got.LogFailure || got.Node != "B" {
			t.Fatalf("missing passive failure: %+v", got)
		}
		changes <- ""
		feed.logs <- mihomo.Log{Type: "info", Payload: "[TCP] src --> dst using " + configgen.AIGroup + "[REJECT]"}
		if got := <-output; got.Active || !got.Fault || got.Node != "" {
			t.Fatalf("missed AI demand on blocked route: %+v", got)
		}
		cancel()
		synctest.Wait()
		if feed.stops != feed.starts {
			t.Fatal("connection subscriber leaked")
		}
	})
}
