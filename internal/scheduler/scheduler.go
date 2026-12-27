// Package scheduler owns the AI selector. A single event loop commits all
// route changes. Probe workers can only return measurements, never select.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
)

type Scheduler struct {
	router   engine.Router
	feed     engine.Telemetry
	probe    engine.Prober
	opts     Options
	initial  []configgen.Node
	commands chan command
	done     chan struct{}
	started  atomic.Bool
	status   atomic.Pointer[engine.Status]
}

var _ engine.Scheduler = (*Scheduler)(nil)
var ErrStopped = errors.New("scheduler stopped")
var ErrBusy = errors.New("selection already in progress")
var ErrCooldown = errors.New("node is still cooling down")

type command struct {
	kind   string
	target string
	policy engine.Policy
	nodes  []configgen.Node
	apply  func(context.Context) ([]configgen.Node, error)
	reply  chan error
}

func New(r engine.Router, feed engine.Telemetry, probe engine.Prober, nodes []configgen.Node, opts Options) (*Scheduler, error) {
	if r == nil || probe == nil || feed == nil {
		return nil, errors.New("router, telemetry and prober are required")
	}
	o, err := normalize(opts)
	if err != nil {
		return nil, err
	}
	if err = validNodes(nodes); err != nil {
		return nil, err
	}
	s := &Scheduler{router: r, feed: feed, probe: probe, initial: slices.Clone(nodes), opts: o, commands: make(chan command), done: make(chan struct{})}
	s.status.Store(&engine.Status{State: "starting", Policy: o.Policy, Mode: o.Mode})
	return s, nil
}

func (s *Scheduler) Snapshot() engine.Status {
	st := *s.status.Load()
	st.Candidates = slices.Clone(st.Candidates)
	st.Policy.Regions = slices.Clone(st.Policy.Regions)
	st.Policy.Denied = slices.Clone(st.Policy.Denied)
	st.Cooldowns = maps.Clone(st.Cooldowns)
	for k, v := range st.Cooldowns {
		if !time.Now().Before(v) {
			delete(st.Cooldowns, k)
		}
	}
	return st
}

// Once accepted, a policy change belongs to the scheduler until superseded.
// Canceling the caller's context only stops waiting for its result.
func (s *Scheduler) submit(ctx context.Context, c command) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.reply = make(chan error, 1)
	select {
	case <-s.done:
		return ErrStopped
	case <-ctx.Done():
		return ctx.Err()
	case s.commands <- c:
	}
	select {
	case err := <-c.reply:
		return err
	case <-s.done:
		return ErrStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Scheduler) SetPolicy(ctx context.Context, p engine.Policy) error {
	policy, err := normalizePolicy(p)
	if err != nil {
		return err
	}
	return s.submit(ctx, command{kind: "policy", policy: policy})
}
func (s *Scheduler) SetNodes(ctx context.Context, n []configgen.Node) error {
	if err := validNodes(n); err != nil {
		return err
	}
	return s.submit(ctx, command{kind: "inventory", nodes: slices.Clone(n)})
}

// Refresh serializes an already downloaded subscription's activation with
// selector changes. On validation/rollback failure the prior state survives.
// The callback must not call back into this scheduler.
func (s *Scheduler) Refresh(ctx context.Context, apply func(context.Context) ([]configgen.Node, error)) error {
	if apply == nil {
		return errors.New("missing refresh callback")
	}
	return s.submit(ctx, command{kind: "inventory", apply: apply})
}

func (s *Scheduler) NextInRegion(ctx context.Context) error {
	return s.submit(ctx, command{kind: manual})
}

// Pick checks a single named outbound from the current inventory. A manual
// choice can move the sticky pin, but cannot override the region policy.
func (s *Scheduler) Pick(ctx context.Context, name string) error {
	return s.submit(ctx, command{kind: pick, target: name})
}

func (s *Scheduler) Retry(ctx context.Context) error { return s.submit(ctx, command{kind: "retry"}) }

type task struct {
	kind    string
	reply   chan error
	cancel  context.CancelFunc
	result  <-chan outcome
	trigger observation
}

type machine struct {
	*Scheduler
	ctx                  context.Context
	workers              sync.WaitGroup
	changes              chan string
	nodes                []configgen.Node
	policy               engine.Policy
	results              map[configgen.Node]engine.Result
	cool                 map[configgen.Node]time.Time
	current              configgen.Node
	pin                  string // retained across a failure; an automatic retry cannot change country
	changed, timeToRetry time.Time
	obs                  observation
	job                  *task
	timer                *time.Timer
	state, problem       string
}

func (s *Scheduler) Run(parent context.Context) error {
	if !s.started.CompareAndSwap(false, true) {
		return errors.New("scheduler already started")
	}
	defer close(s.done)
	ctx, cancel := context.WithCancel(parent)
	m := &machine{Scheduler: s, ctx: ctx, nodes: s.initial, policy: s.opts.Policy,
		changes: make(chan string, 1), results: make(map[configgen.Node]engine.Result), cool: make(map[configgen.Node]time.Time)}
	events := make(chan observation)
	defer func() {
		cancel()
		m.abort()
		m.disarm()
		m.workers.Wait()
		m.state = "stopped"
		m.obs = observation{}
		m.publish()
	}()
	// Never trust a selection left over from another instance.
	selected, err := s.router.Current(ctx)
	if err != nil {
		return err
	}
	if selected != configgen.Blocked {
		if err = m.selectNode(configgen.Node{}, ""); err != nil {
			return err
		}
	}
	m.workers.Go(func() { observe(ctx, s.feed, m.changes, events, s.opts.Interval, s.opts.Stall) })
	m.start(screen, nil)
	for {
		var beat <-chan time.Time
		var result <-chan outcome
		if m.timer != nil {
			beat = m.timer.C
		}
		if m.job != nil {
			result = m.job.result
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case cmd := <-s.commands:
			if err = m.command(cmd); err != nil {
				return err
			}
		case obs := <-events:
			if obs.Node != m.current.Name {
				continue
			}
			m.obs = obs
			// A recovered or ended flow invalidates a stall-only suspicion. A
			// correlated dial failure is independent evidence and remains useful.
			if j := m.job; j != nil && j.kind == confirm && j.reply == nil && !j.trigger.LogFailure && !sameStall(j.trigger, obs) {
				m.abort()
				m.state = "locked"
			}
			if !obs.Active {
				m.disarm()
				if m.job != nil && m.job.kind == heartbeat {
					m.abort()
					m.state = "locked"
				}
			}
			if obs.Fault && m.job != nil && (m.job.kind == heartbeat || (obs.LogFailure && m.job.kind == confirm && !m.job.trigger.LogFailure && m.job.reply == nil)) {
				m.abort()
			}
			if obs.Fault && m.job == nil {
				if m.current.Name != "" {
					m.start(confirm, nil)
				} else if !time.Now().Before(m.timeToRetry) {
					m.start(screen, nil)
				}
			}
			m.arm()
			m.publish()
		case <-beat:
			m.timer = nil
			if m.job == nil && m.obs.Active && m.current.Name != "" {
				m.start(heartbeat, nil)
			}
		case out := <-result:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err = m.finish(out); err != nil {
				return err
			}
		}
	}
}

func sameStall(a, b observation) bool {
	for id, n := range a.Downloads {
		if latest, ok := b.Downloads[id]; ok && n == latest {
			return true
		}
	}
	return false
}

func (m *machine) arm() {
	if m.timer == nil && m.job == nil && m.obs.Active && m.current.Name != "" {
		m.timer = time.NewTimer(m.opts.Heartbeat)
	}
}
func (m *machine) disarm() {
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
}
func (m *machine) abort() {
	if m.job == nil {
		return
	}
	m.job.cancel()
	if m.job.reply != nil {
		m.job.reply <- ErrSuperseded
	}
	m.job = nil
}

func (m *machine) start(kind string, reply chan error) {
	if kind == screen && m.pin != "" {
		kind = rescue
	}
	p := plan{kind: kind, policy: m.policy, current: m.current, country: m.pin, candidates: m.shortlist(kind)}
	if kind == confirm && reply == nil && m.obs.LogFailure {
		p.fastBudget = min(4*time.Second, max(850*time.Millisecond, 2*m.results[m.current].Latency))
	}
	m.launch(p, reply)
}

func (m *machine) launch(p plan, reply chan error) {
	m.disarm()
	ctx, cancel := context.WithCancel(m.ctx)
	results := make(chan outcome, 1)
	m.job = &task{kind: p.kind, reply: reply, cancel: cancel, result: results, trigger: m.obs}
	m.obs.LogFailure = false
	m.obs.Fault = false
	m.state = p.kind
	if p.kind == pick {
		m.state = manual
	}
	m.problem = ""
	m.publish()
	m.workers.Go(func() { results <- p.run(ctx, m.probe) })
}

func (m *machine) publish() {
	st := &engine.Status{Current: m.current.Name, Country: m.pin, State: m.state, Active: m.obs.Active, Policy: m.policy, Mode: m.opts.Mode,
		LastError: m.problem, ChangedAt: m.changed, Cooldowns: map[string]time.Time{}}
	if m.current.Name == "" {
		st.Country = ""
	}
	st.Candidates = make([]engine.Result, 0, len(m.nodes))
	for _, n := range m.nodes {
		r := m.results[n]
		r.Node = n
		st.Candidates = append(st.Candidates, r)
	}
	for n, v := range m.cool {
		if time.Now().Before(v) {
			st.Cooldowns[n.Name] = v
		} else {
			delete(m.cool, n)
		}
	}
	prev := m.status.Swap(st)
	if f := m.opts.Notify; f != nil && (prev.Current != st.Current || prev.Country != st.Country || prev.State != st.State || prev.Active != st.Active || prev.LastError != st.LastError) {
		f()
	}
}

// Read back the effective selector before publishing a switch. Treat any
// ambiguous controller failure as fatal so the host can shut down safely.
func (m *machine) selectNode(n configgen.Node, country string) error {
	ctx, cancel := context.WithTimeout(m.ctx, 2*time.Second)
	defer cancel()
	if err := m.router.Lock(ctx, n); err != nil {
		return fmt.Errorf("set AI selector: %w", err)
	}
	name := n.Name
	if name == "" {
		name = configgen.Blocked
	}
	got, err := m.router.Current(ctx)
	if err != nil {
		return err
	}
	if got != name {
		return errors.New("AI selector readback mismatch")
	}
	m.current, m.pin = n, country
	m.changed = time.Now()
	m.obs = observation{Node: n.Name}
	m.disarm()
	select {
	case <-m.changes:
	default:
	}
	m.changes <- n.Name
	return nil
}

func (m *machine) command(c command) error {
	// A card click never interrupts a fault confirmation or an in-flight
	// choice. Policy and inventory updates still invalidate stale work.
	if m.job != nil && (c.kind == pick || (m.job.kind == pick && (c.kind == manual || c.kind == "retry"))) {
		c.reply <- ErrBusy
		return nil
	}
	if c.kind == pick {
		for _, node := range m.nodes {
			if node.Name != c.target {
				continue
			}
			if time.Now().Before(m.cool[node]) {
				c.reply <- ErrCooldown
				return nil
			}
			// Treat a repeat click as a health check to detect an exit drift.
			if node == m.current {
				m.start(confirm, c.reply)
				return nil
			}
			// Preserve the exact fingerprint and probe again, even if the
			// previous measurement of this name qualified in another region.
			m.launch(plan{kind: pick, policy: m.policy, candidates: []configgen.Node{node}}, c.reply)
			return nil
		}
		c.reply <- ErrNoCandidate
		return nil
	}
	if c.kind == manual && m.current.Name == "" {
		c.reply <- ErrNoCandidate
		return nil
	}
	if c.apply != nil {
		nodes, err := c.apply(m.ctx)
		if err != nil {
			c.reply <- err
			return nil
		}
		if err = validNodes(nodes); err != nil {
			return err
		}
		c.nodes = slices.Clone(nodes)
	}
	if c.kind == "inventory" && slices.Equal(m.nodes, c.nodes) && (m.current.Name != "" || m.job != nil) {
		c.reply <- nil
		return nil
	}
	recheck := m.job != nil && m.job.kind == confirm && m.job.reply == nil
	m.abort()
	switch c.kind {
	case "inventory":
		m.nodes = c.nodes
		keep := make(map[configgen.Node]bool, len(m.nodes))
		for _, n := range m.nodes {
			keep[n] = true
		}
		for n := range m.results {
			if !keep[n] {
				delete(m.results, n)
				delete(m.cool, n)
			}
		}
	case "policy":
		m.policy = c.policy
		if m.current.Name == "" {
			m.pin = ""
		}
	case manual:
		m.start(manual, c.reply)
		return nil
	case "retry":
		if m.current.Name != "" {
			m.start(confirm, c.reply)
			return nil
		}
	}
	if m.current.Name != "" {
		if allowed(m.policy, m.pin) && slices.Contains(m.nodes, m.current) {
			if recheck {
				m.start(confirm, nil)
				c.reply <- nil
				return nil
			}
			m.state = "locked"
			m.problem = ""
			m.arm()
			m.publish()
			c.reply <- nil
			return nil
		}
		target := m.pin
		if c.kind == "policy" {
			target = ""
		}
		if err := m.selectNode(configgen.Node{}, target); err != nil {
			return err
		}
	}
	m.start(screen, c.reply)
	return nil
}

func (m *machine) finish(o outcome) error {
	job := m.job
	job.cancel()
	m.job = nil
	for _, r := range o.results {
		m.results[r.Node] = r
	}
	old := m.current
	switch {
	case job.kind == pick:
		// An explicit choice doesn't imply the old route was faulty. Keep
		// its existing streams and leave it eligible for future failover.
		if o.winner.Node.Name != "" && (old != o.winner.Node || m.pin != o.winner.Country) {
			if err := m.selectNode(o.winner.Node, o.winner.Country); err != nil {
				return err
			}
		}
		m.state = "locked"
		if m.current.Name == "" {
			m.state = "blocked"
		}
	case o.keep:
		m.state = "locked"
	case o.drift && o.winner.Node.Name == "":
		// A new country is not an authorization to migrate. Fail closed first.
		if err := m.selectNode(configgen.Node{}, m.pin); err != nil {
			return err
		}
		m.cool[old] = time.Now().Add(m.opts.Cooldown)
		m.start(screen, job.reply)
		return nil
	case o.winner.Node.Name != "":
		previousObs := m.obs
		if err := m.selectNode(o.winner.Node, o.winner.Country); err != nil {
			return err
		}
		m.state = "locked"
		if old.Name != "" {
			cool := m.opts.Retry
			if job.kind == manual || o.drift {
				cool = m.opts.Cooldown
			}
			m.cool[old] = time.Now().Add(cool)
			m.publish()
			if job.kind != manual {
				if err := m.cleanup(old.Name, job.trigger, previousObs); err != nil {
					m.problem = "switched, cleanup failed: " + err.Error()
				}
			}
		}
	case job.kind == manual:
		// A failed manual swap must leave the last usable route in place.
		m.state = "locked"
	default:
		if old.Name != "" {
			if err := m.selectNode(configgen.Node{}, m.pin); err != nil {
				return err
			}
		}
		m.state = "blocked"
		m.timeToRetry = time.Now().Add(m.opts.Retry)
	}
	if o.err != nil {
		m.problem = o.err.Error()
	}
	m.arm()
	m.publish()
	if job.reply != nil {
		job.reply <- o.err
	}
	return nil
}

func (m *machine) cleanup(old string, trigger, latest observation) error {
	if len(trigger.Stalled) == 0 || len(latest.Stalled) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(m.ctx, 2*time.Second)
	defer cancel()
	current, err := m.feed.Connections(ctx)
	if err != nil {
		return err
	}
	var ids []string
	for _, c := range current {
		before, suspect := trigger.Downloads[c.ID]
		recent, still := latest.Downloads[c.ID]
		if suspect && still && before == recent && recent == c.Download && c.OnRoute(configgen.AIGroup, old) {
			ids = append(ids, c.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return m.router.CloseStalled(ctx, old, ids)
}
