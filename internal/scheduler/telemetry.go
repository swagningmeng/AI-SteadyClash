package scheduler

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/mihomo"
)

// Fault asks the scheduler to verify the route. It is never proof that a
// particular stream may be closed. Stalled is the current set of suspects.
type observation struct {
	Node                      string
	Active, Fault, LogFailure bool
	Stalled                   []string
	Downloads                 map[string]int64
}

type transfer struct {
	upload, download int64
	waiting          time.Time
	stalled          bool
	seen             uint64
}

type traffic struct {
	node                      string
	flows                     map[string]transfer
	generation                uint64
	previousError, lastSignal time.Time
}

// sample returns whether visible activity changed and whether a new
// unanswered upload warrants a probe. Silence after a reply is normal for
// SSE/gRPC. A snapshot with traffic in both directions cannot tell us which
// came last, so only a later upload without subsequent downloads can arm it.
func (t *traffic) sample(frame []mihomo.Connection, now time.Time, stall time.Duration) (changed, suspect bool) {
	wasActive := len(t.flows) > 0
	t.generation++
	for _, c := range frame {
		if c.ID == "" || !c.OnRoute(configgen.AIGroup, t.node) {
			continue
		}
		f := t.flows[c.ID]
		if c.Download != f.download || c.Upload < f.upload {
			changed = changed || f.stalled
			f.waiting = time.Time{}
			f.stalled = false
		} else if c.Upload > f.upload && f.waiting.IsZero() {
			f.waiting = now
		}
		if !f.stalled && !f.waiting.IsZero() && now.Sub(f.waiting) >= stall {
			f.stalled = true
			suspect = true
			changed = true
		}
		f.upload, f.download, f.seen = c.Upload, c.Download, t.generation
		if t.flows == nil {
			t.flows = make(map[string]transfer)
		}
		t.flows[c.ID] = f
	}
	for id, f := range t.flows {
		if f.seen != t.generation {
			changed = changed || f.stalled
			delete(t.flows, id)
		}
	}
	if len(t.flows) == 0 {
		t.flows = nil
	}
	return changed || wasActive != (len(t.flows) > 0), suspect
}

func (t *traffic) suspects() []string {
	var ids []string
	for id, f := range t.flows {
		if f.stalled {
			ids = append(ids, id)
		}
	}
	return ids
}

const (
	dialWindow  = 10 * time.Second
	signalDelay = 2 * time.Second
)

// Successful Mihomo dials end in "using selector[outbound]". A warning
// normally starts with "dial selector (match …) ... error: …". Check the
// actual route field, never just a substring of a URL, process or error.
func (t *traffic) log(l mihomo.Log, now time.Time) (wake, fault bool) {
	msg := strings.TrimSpace(l.Payload)
	msg = strings.TrimPrefix(strings.TrimPrefix(msg, "[TCP] "), "[UDP] ")
	name := t.node
	if name == "" {
		name = configgen.Blocked
	}
	route := configgen.AIGroup + "[" + name + "]"
	if l.Type == "info" {
		if !strings.HasSuffix(msg, "using "+route) {
			return false, false
		}
		t.previousError = time.Time{}
		if t.node != "" {
			return true, false
		}
		// REJECT still logs a successful dial to its no-op connection.
	} else {
		if !routeError(msg, route, t.node) {
			return false, false
		}
		if t.node != "" && (t.previousError.IsZero() || now.Sub(t.previousError) > dialWindow) {
			t.previousError = now
			return false, false
		}
		t.previousError = time.Time{}
	}
	if !t.lastSignal.IsZero() && now.Sub(t.lastSignal) < signalDelay {
		return false, false
	}
	t.lastSignal = now
	return false, true
}

func routeError(msg, route, node string) bool {
	body, dial := strings.CutPrefix(msg, "dial ")
	if !dial {
		body = strings.TrimPrefix(strings.TrimPrefix(body, "forward "), "relay ")
	}
	// The daily and probe groups can share the very same leaf. Never infer
	// an AI failure from a leaf nested under one of those other selectors.
	matches := func(name string) bool {
		rest, ok := strings.CutPrefix(body, name)
		if name == "" || !ok {
			return false
		}
		return rest == "" || strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, ":")
	}
	if !matches(configgen.AIGroup) && !matches(route) {
		// A bare leaf can contain spaces and brackets. "US A" must not match
		// "US A 2". Require a real field separator or an explicit error.
		rest, ok := strings.CutPrefix(body, node)
		if node == "" || !ok || !afterLeaf(rest) {
			if dial || (!strings.HasSuffix(body, " using "+route) && !strings.Contains(body, " using "+route+" ")) {
				return false
			}
		}
	}
	if dial {
		return true
	}
	s := strings.ToLower(body)
	return strings.Contains(s, "i/o timeout") || strings.Contains(s, "connection reset") ||
		strings.Contains(s, "eof") || strings.Contains(s, "dial failed") || strings.Contains(s, "broken pipe")
}

func afterLeaf(rest string) bool {
	if rest == "" || strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, " (match ") {
		return true
	}
	rest, ok := strings.CutPrefix(rest, " ")
	if !ok {
		return false
	}
	for _, prefix := range []string{"error:", "failed", "i/o timeout", "connection reset", "EOF", "dial failed", "broken pipe"} {
		if strings.HasPrefix(rest, prefix) {
			return true
		}
	}
	source, _, _ := strings.Cut(rest, " ")
	address, _, _ := strings.Cut(source, "(")
	_, err := netip.ParseAddrPort(address)
	return err == nil
}

// An idle log subscription has no polling timeout. Only an actual disconnect
// schedules a reconnect, with a cap for prolonged controller outages.
func reconnectTelemetry(ctx context.Context, watch func(received func())) {
	const base = 100 * time.Millisecond
	wait := base
	for ctx.Err() == nil {
		watch(func() { wait = base })
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(5*time.Second, wait*2)
	}
}

type logEvent struct {
	entry     mihomo.Log
	reconcile bool
}

func pumpLogs(ctx context.Context, feed engine.Telemetry, logs chan<- logEvent) {
	reconnectTelemetry(ctx, func(received func()) {
		select {
		case logs <- logEvent{reconcile: true}:
		case <-ctx.Done():
			return
		}
		_ = feed.WatchLogs(ctx, func(l mihomo.Log) error {
			received()
			switch l.Type {
			case "info":
				if !strings.Contains(l.Payload, "using "+configgen.AIGroup+"[") {
					return nil
				}
			case "warning", "warn", "error":
			default:
				return nil
			}
			select {
			case logs <- logEvent{entry: l}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	})
}

func pumpConnections(ctx context.Context, feed engine.Telemetry, interval time.Duration, frames chan<- []mihomo.Connection) {
	reconnectTelemetry(ctx, func(received func()) {
		_ = feed.WatchConnections(ctx, interval, func(current []mihomo.Connection) error {
			received()
			select {
			case frames <- current:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	})
}

// observe owns all per-route state. Only the event-driven log feed stays open
// while idle. A single local snapshot covers connections made while the log
// feed was down or while a selection was being applied.
func observe(ctx context.Context, feed engine.Telemetry, changes <-chan string, out chan<- observation, interval, stall time.Duration) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	logs := make(chan logEvent)
	wg.Go(func() { pumpLogs(ctx, feed, logs) })
	var t traffic
	var frames <-chan []mihomo.Connection
	var stop context.CancelFunc
	var reconcile <-chan time.Time
	var freshDial bool
	start := func() {
		reconcile = nil
		if frames != nil {
			return
		}
		watchCtx, watchCancel := context.WithCancel(ctx)
		stop = watchCancel
		ch := make(chan []mihomo.Connection)
		frames = ch
		wg.Go(func() { pumpConnections(watchCtx, feed, interval, ch) })
	}
	// Coalesce observations if the scheduler is handling a selection. Never
	// block reading a node change or carry queued alerts into a new route.
	var ready chan<- observation
	var pending observation
	emit := func(fault, fromLog bool) {
		pending.Node = t.node
		pending.Active = len(t.flows) > 0
		pending.LogFailure = pending.LogFailure || fromLog
		pending.Stalled = t.suspects()
		pending.Downloads = nil
		if len(pending.Stalled) > 0 {
			pending.Downloads = make(map[string]int64, len(pending.Stalled))
			for _, id := range pending.Stalled {
				pending.Downloads[id] = t.flows[id].download
			}
		}
		pending.Fault = fault || pending.LogFailure || (pending.Fault && len(pending.Stalled) > 0)
		ready = out
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ready <- pending:
			ready = nil
			pending = observation{}
		case node, ok := <-changes:
			if !ok {
				return
			}
			if stop != nil {
				stop()
				stop = nil
			}
			frames = nil
			freshDial = false
			t = traffic{node: node}
			ready = nil
			pending = observation{}
			reconcile = nil
			if node != "" {
				reconcile = time.After(50 * time.Millisecond)
			}
		case l := <-logs:
			if l.reconcile {
				if frames == nil && t.node != "" {
					reconcile = time.After(50 * time.Millisecond)
				}
				continue
			}
			wake, fault := t.log(l.entry, time.Now())
			if wake {
				// Mihomo logs the dial just before registering its tracker. Permit
				// one empty frame before shutting down a freshly woken subscription.
				freshDial = true
				start()
			}
			if fault {
				emit(true, true)
			}
		case <-reconcile:
			reconcile = nil
			check, done := context.WithTimeout(ctx, time.Second)
			current, err := feed.Connections(check)
			done()
			if err != nil {
				start()
				continue
			}
			if changed, suspect := t.sample(current, time.Now(), stall); changed {
				emit(suspect, false)
			}
			if len(t.flows) > 0 {
				start()
			}
		case frame := <-frames:
			changed, suspect := t.sample(frame, time.Now(), stall)
			if changed {
				emit(suspect, false)
			}
			if len(t.flows) == 0 && !freshDial {
				stop()
				stop = nil
				frames = nil
			}
			freshDial = false
		}
	}
}
