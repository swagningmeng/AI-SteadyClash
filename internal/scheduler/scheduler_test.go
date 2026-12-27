package scheduler

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/mihomo"
	"aisteadyclash/internal/prober"
)

type mockCore struct {
	selected      string
	selectedNode  configgen.Node
	selectedNames []string
	closed        []string
}

func (r *mockCore) Lock(_ context.Context, n configgen.Node) error {
	r.selected = n.Name
	r.selectedNode = n
	if r.selected == "" {
		r.selected = configgen.Blocked
	}
	r.selectedNames = append(r.selectedNames, r.selected)
	return nil
}
func (r *mockCore) Current(context.Context) (string, error) { return r.selected, nil }
func (r *mockCore) CloseStalled(_ context.Context, old string, ids []string) error {
	if old == r.selected {
		return errors.New("must switch before closing")
	}
	r.closed = append(r.closed, ids...)
	return nil
}
func (r *mockCore) WithProbe(context.Context, configgen.Node, func(*url.URL) error) error {
	panic("unexpected route")
}

type measurement struct {
	loc  string
	ms   int
	err  error
	wait time.Duration
}
type meter struct {
	table      map[string]measurement
	calls      atomic.Int32
	heartbeats atomic.Int32
}

func (f *meter) Check(ctx context.Context, n configgen.Node) (engine.Result, error) {
	f.calls.Add(1)
	v := f.table[n.Name]
	if v.wait > 0 {
		select {
		case <-ctx.Done():
			return engine.Result{}, ctx.Err()
		case <-time.After(v.wait):
		}
	}
	ok := v.err == nil
	return engine.Result{Node: n, Country: v.loc, TraceOK: v.loc != "", OpenAIOK: ok, GoogleOK: ok, Latency: time.Duration(v.ms) * time.Millisecond}, v.err
}
func (f *meter) Alive(_ context.Context, n configgen.Node) (string, error) {
	f.heartbeats.Add(1)
	v := f.table[n.Name]
	return v.loc, v.err
}

type rig struct {
	*Scheduler
	f     *meter
	core  *mockCore
	feed  *fakeTelemetry
	nodes []configgen.Node
}

func setup(t *testing.T, exits ...measurement) *rig {
	t.Helper()
	r := &rig{core: &mockCore{selected: configgen.Blocked}, f: &meter{table: make(map[string]measurement)}, feed: &fakeTelemetry{logs: make(chan mihomo.Log), frames: make(chan []mihomo.Connection)}}
	for i, x := range exits {
		name := fmt.Sprintf("N%02d", i)
		r.nodes = append(r.nodes, configgen.Node{Name: name})
		r.f.table[name] = x
	}
	s, err := New(r.core, r.feed, r.f, r.nodes, Options{})
	if err != nil {
		t.Fatal(err)
	}
	r.Scheduler = s
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-s.done })
	go func() {
		if err := s.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	synctest.Wait()
	return r
}
func (r *rig) expect(t *testing.T, want string) {
	t.Helper()
	synctest.Wait()
	st := r.Snapshot()
	selected := want
	if want == "" {
		selected = configgen.Blocked
	}
	if st.Current != want || r.core.selected != selected {
		t.Fatalf("expected %s; selector=%s status=%+v", want, r.core.selected, st)
	}
}
func (r *rig) logError() {
	r.feed.logs <- mihomo.Log{Type: "warning", Payload: "[TCP] dial " + configgen.AIGroup + " (match ...) example error: i/o timeout"}
	synctest.Wait()
}

func TestPolicyAndStickiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "HK", ms: 1}, measurement{loc: "JP", ms: 2}, measurement{loc: "US", ms: 8}, measurement{loc: "US", ms: 9})
		r.expect(t, "N02")
		ctx := t.Context()
		st := r.Snapshot()
		if st.Country != "US" || st.Candidates[0].Country != "HK" {
			t.Fatal(st)
		}
		st.Candidates[2].Country = "CN"
		st.Policy.Regions[0] = "RU"
		if r.Snapshot().Policy.Regions[0] != "US" || r.Snapshot().Candidates[2].Country != "US" {
			t.Fatal("mutable snapshot")
		}
		r.f.table["N03"] = measurement{loc: "US", ms: 1}
		if err := r.Retry(ctx); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N02")
		policy := engine.Defaults()
		policy.Regions = []string{"jp", "us"}
		if err := r.SetPolicy(ctx, policy); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N02")
		if err := r.NextInRegion(ctx); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N03")
		if err := r.NextInRegion(ctx); !errors.Is(err, ErrNoCandidate) {
			t.Fatal("manual cooldown ignored", err)
		}
		r.expect(t, "N03")
		time.Sleep(31 * time.Minute)
		synctest.Wait()
		if len(r.Snapshot().Cooldowns) != 0 {
			t.Fatal("stale cooldown")
		}
		if err := r.NextInRegion(ctx); err != nil {
			t.Fatal(err)
		}
		policy.LockedRegion = "jp"
		if err := r.SetPolicy(ctx, policy); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N01")
		if !slices.Contains(r.core.selectedNames, configgen.Blocked) {
			t.Fatal("old region was not blocked on policy change")
		}
		for _, bad := range []engine.Policy{{}, {Regions: []string{"UK"}}, {Regions: []string{"US", "HK"}}, {Regions: []string{"US"}, LockedRegion: "SG"}} {
			if err := r.SetPolicy(ctx, bad); err == nil {
				t.Fatal("invalid policy", bad)
			}
		}
		r.expect(t, "N01")
	})
}

func TestPassiveFaultAndNoCrossRegionFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "US", ms: 15}, measurement{loc: "US", ms: 20}, measurement{loc: "SG", ms: 1})
		r.f.table["N00"] = measurement{err: prober.ErrDenied}
		initial := r.f.calls.Load()
		r.logError()
		r.expect(t, "N00")
		if r.f.calls.Load() != initial {
			t.Fatal("one error triggered active checks")
		}
		r.logError()
		r.expect(t, "N01")
		if len(r.core.closed) != 0 {
			t.Fatal("closed healthy streams on log errors")
		}
		r.f.table["N01"] = measurement{err: prober.ErrDenied}
		r.logError()
		r.logError()
		r.expect(t, "")
		initial = r.f.calls.Load()
		time.Sleep(time.Hour)
		synctest.Wait()
		if initial != r.f.calls.Load() || r.f.heartbeats.Load() != 0 {
			t.Fatal("blocked route polled while idle")
		}
		r.f.table["N00"] = measurement{loc: "US"}
		r.feed.logs <- mihomo.Log{Type: "info", Payload: "[TCP] test using " + configgen.AIGroup + "[REJECT]"}
		r.expect(t, "N00")
	})
}

func TestHeartbeatDriftAndIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "US", ms: 1}, measurement{loc: "US", ms: 50}, measurement{loc: "JP", ms: 5})
		r.expect(t, "N00")
		time.Sleep(time.Hour)
		if r.f.calls.Load() != 3 || r.f.heartbeats.Load() != 0 {
			t.Fatal("idle probing")
		}
		r.feed.logs <- mihomo.Log{Type: "info", Payload: "[TCP] ok using " + configgen.AIGroup + "[N00]"}
		r.feed.frames <- []mihomo.Connection{observedFlow("healthy", "N00", configgen.AIGroup, 90, 110)}
		synctest.Wait()
		time.Sleep(119 * time.Second)
		synctest.Wait()
		if r.f.heartbeats.Load() != 0 {
			t.Fatal("early heartbeat")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if r.f.heartbeats.Load() != 1 || r.f.calls.Load() != 3 {
			t.Fatal("unexpected heartbeat/scan count")
		}
		r.f.table["N00"] = measurement{loc: "HK"}
		time.Sleep(120 * time.Second)
		r.expect(t, "N01")
		if !slices.Equal(r.core.selectedNames, []string{"N00", configgen.Blocked, "N01"}) {
			t.Fatal("country drift did not fail closed", r.core.selectedNames)
		}
	})
}

func TestRecoveryBeforeVerdict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "US", ms: 1}, measurement{loc: "US", ms: 2})
		r.expect(t, "N00")
		r.f.table["N00"] = measurement{err: prober.ErrDenied, wait: time.Second}
		r.feed.logs <- mihomo.Log{Type: "info", Payload: "[TCP] ok using " + configgen.AIGroup + "[N00]"}
		unanswered := []mihomo.Connection{observedFlow("stall", "N00", configgen.AIGroup, 100, 0)}
		r.feed.frames <- unanswered
		synctest.Wait()
		time.Sleep(46 * time.Second)
		r.feed.frames <- unanswered
		synctest.Wait()
		if r.Snapshot().State != confirm {
			t.Fatal("missing verification")
		}
		r.feed.frames <- []mihomo.Connection{observedFlow("stall", "N00", configgen.AIGroup, 100, 12)}
		synctest.Wait()
		time.Sleep(3 * time.Second)
		r.expect(t, "N00")
		if len(r.core.closed) != 0 {
			t.Fatal("recovered connection deleted")
		}
	})
}

func TestRefreshIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "US", ms: 10, wait: time.Second}, measurement{loc: "US", ms: 80})
		ctx := t.Context()
		for range 3 {
			if err := r.SetNodes(ctx, r.nodes); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(2 * time.Second)
		r.expect(t, "N00")
		if r.f.calls.Load() != 2 {
			t.Fatal("identical refresh restarted probes")
		}
		invalid := errors.New("invalid file")
		if err := r.Refresh(ctx, func(context.Context) ([]configgen.Node, error) { return nil, invalid }); !errors.Is(err, invalid) {
			t.Fatal(err)
		}
		r.expect(t, "N00")
		next := slices.Clone(r.nodes)
		next[0].Fingerprint[0] = 42
		r.f.table["N00"] = measurement{loc: "CN"}
		if err := r.Refresh(ctx, func(context.Context) ([]configgen.Node, error) { return next, nil }); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N01")
	})
}

func TestBoundedScreenAndLocalError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exits := make([]measurement, 40)
		for i := range exits {
			exits[i] = measurement{loc: "US", ms: i + 1, wait: time.Hour}
		}
		exits[0].wait = 0
		r := setup(t, exits...)
		time.Sleep(21 * time.Second)
		r.expect(t, "N00")
		if r.f.calls.Load() > 6 {
			t.Fatal("unexpected number of checks")
		}
		r.f.table["N00"] = measurement{err: prober.ErrRoute}
		r.logError()
		r.logError()
		r.expect(t, "N00")
	})
}

func TestCleanupRequiresConsistentEvidence(t *testing.T) {
	feed := &fakeTelemetry{initial: []mihomo.Connection{
		observedFlow("a", "old", configgen.AIGroup, 1, 0),
		observedFlow("b", "old", configgen.AIGroup, 1, 9),
		observedFlow("c", "old", configgen.DailyGroup, 1, 0),
		observedFlow("d", "new", configgen.AIGroup, 1, 0),
		observedFlow("e", "old", configgen.AIGroup, 1, 0),
	}}
	core := &mockCore{selected: "new"}
	m := machine{Scheduler: &Scheduler{feed: feed, router: core}, ctx: t.Context()}
	a := observation{Stalled: []string{"a", "b", "c", "d", "e"}, Downloads: map[string]int64{"a": 0, "b": 0, "c": 0, "d": 0, "e": 0}}
	b := observation{Stalled: []string{"a", "b", "c", "d"}, Downloads: map[string]int64{"a": 0, "b": 0, "c": 0, "d": 0}}
	if err := m.cleanup("old", a, b); err != nil || !slices.Equal(core.closed, []string{"a"}) {
		t.Fatalf("deleted %v, %v", core.closed, err)
	}
}
