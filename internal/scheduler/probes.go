package scheduler

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/prober"
)

const (
	screen    = "screening"
	rescue    = "recovering"
	confirm   = "verifying"
	manual    = "switching"
	pick      = "pick"
	heartbeat = "heartbeat"
)

var ErrNoCandidate = errors.New("no verified node in the requested region")
var ErrSuperseded = errors.New("selection superseded by newer instructions")

// A plan is immutable after dispatch. Only the event loop can update policy,
// publish a result or touch the AI selector.
type plan struct {
	kind       string
	policy     engine.Policy
	current    configgen.Node
	country    string
	candidates []configgen.Node
	fastBudget time.Duration
}

type outcome struct {
	results []engine.Result
	winner  engine.Result
	keep    bool
	drift   bool
	err     error
}

func healthy(r engine.Result) bool {
	return r.Reason == "" && r.TraceOK && r.OpenAIOK && r.GoogleOK && prober.ValidCountry(r.Country)
}

func (p plan) accepts(r engine.Result) bool {
	return healthy(r) && allowed(p.policy, r.Country) && (p.country == "" || p.country == r.Country)
}

// Order the cached, previously healthy same-country nodes before unknowns.
// Always re-check the exit on the wire before selecting, even for manual swaps.
func (m *machine) shortlist(kind string) []configgen.Node {
	target := m.pin
	if target == "" {
		target = m.policy.LockedRegion
	}
	var matches, others []configgen.Node
	now := time.Now()
	for _, n := range m.nodes {
		if n == m.current || now.Before(m.cool[n]) {
			continue
		}
		r := m.results[n]
		if target != "" && r.Country == target && healthy(r) {
			matches = append(matches, n)
			continue
		}
		if kind != screen && r.Country != "" && r.Country != target {
			continue
		}
		others = append(others, n)
	}
	slices.SortStableFunc(matches, func(a, b configgen.Node) int { return cmp.Compare(m.results[a].Latency, m.results[b].Latency) })
	if kind == screen || kind == rescue {
		// On demand retry, give as-yet unmeasured nodes a chance before
		// resampling previously unsuccessful nodes.
		slices.SortStableFunc(others, func(a, b configgen.Node) int {
			return m.results[a].CheckedAt.Compare(m.results[b].CheckedAt)
		})
	}
	return append(matches, others...)
}

type answer struct {
	result engine.Result
	err    error
}

func check(ctx context.Context, probe engine.Prober, n configgen.Node) answer {
	r, err := probe.Check(ctx, n)
	r.Node = n
	if err != nil && r.Reason == "" {
		r.Reason = "probe failed"
	}
	if r.CheckedAt.IsZero() {
		r.CheckedAt = time.Now()
	}
	return answer{r, err}
}

// A failed heartbeat is a suspicion. A separate full check confirms it.
// A valid trace in a different country immediately invalidates the old exit.
func (p plan) run(ctx context.Context, probe engine.Prober) outcome {
	var out outcome
	if p.kind == heartbeat {
		loc, err := probe.Alive(ctx, p.current)
		if errors.Is(err, prober.ErrRoute) {
			return outcome{keep: true, err: err}
		}
		if err == nil && loc == p.country {
			return outcome{keep: true}
		}
		if err == nil && loc != p.country {
			return outcome{drift: true, results: []engine.Result{{Node: p.current, Country: loc, TraceOK: true, CheckedAt: time.Now(), Reason: "exit country changed"}}}
		}
		p.kind = confirm
	}
	if p.kind == screen || p.kind == pick {
		return p.screen(ctx, probe)
	}
	// Five lanes: confirm the suspect and race up to four replacements.
	// Never wait for a slow losing candidate after the first eligible result.
	// Do not let hundreds of unreachable nodes tie up manual commands or
	// leave a failed route selected indefinitely. Later demand can retry.
	batch, stop := context.WithTimeout(ctx, 8*time.Second)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()
	verified := p.kind == manual || p.kind == rescue
	for offset := 0; offset < len(p.candidates) || !verified; {
		end := min(offset+4, len(p.candidates))
		answers := make(chan answer, 5)
		pending := 0
		launch := func(n configgen.Node, current bool) {
			pending++
			wg.Go(func() {
				sub := batch
				if current && p.fastBudget > 0 {
					// Two independent dial errors have already been observed. Reserve a
					// small part of the one-second fast path for PUT and confirmation.
					var cancel context.CancelFunc
					sub, cancel = context.WithTimeout(batch, p.fastBudget)
					defer cancel()
				}
				answers <- check(sub, probe, n)
			})
		}
		if !verified {
			launch(p.current, true)
		}
		for _, n := range p.candidates[offset:end] {
			launch(n, false)
		}
		offset = end
		for pending > 0 {
			select {
			case <-batch.Done():
				if verified && out.winner.Node.Name != "" {
					return out
				}
				out.err = ErrNoCandidate
				return out
			case a := <-answers:
				pending--
				r := a.result
				out.results = append(out.results, r)
				if r.Node == p.current {
					if errors.Is(a.err, prober.ErrRoute) {
						out.keep = true
						out.err = a.err
						return out
					}
					if p.accepts(r) {
						out.keep = true
						return out
					}
					verified = true
					if r.TraceOK && r.Country != p.country {
						out.drift = true
						return out
					}
				} else if p.accepts(r) && (out.winner.Node.Name == "" || r.Latency < out.winner.Latency) {
					out.winner = r
				}
				if verified && out.winner.Node.Name != "" {
					return out
				}
			}
		}
		if offset >= len(p.candidates) {
			break
		}
	}
	out.err = ErrNoCandidate
	return out
}

// Startup/explicit policy changes rank only complete checks, first by
// configured region, then by measured end-to-end latency. At most five
// exchanges are in flight, even for very large subscriptions.
func (p plan) screen(ctx context.Context, probe engine.Prober) outcome {
	var out outcome
	// Keep the cold start bounded even with thousands of unreachable exits.
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	preferred := p.policy.Regions[0]
	if p.policy.LockedRegion != "" {
		preferred = p.policy.LockedRegion
	}
	verified := 0
	pending := make(chan answer, configgen.ProbeCount)
	next := 0
	launch := func() {
		n := p.candidates[next]
		next++
		wg.Go(func() { pending <- check(ctx, probe, n) })
	}
	for range min(configgen.ProbeCount, len(p.candidates)) {
		launch()
	}
screenLoop:
	for range p.candidates {
		select {
		case <-ctx.Done():
			break screenLoop
		case a := <-pending:
			out.results = append(out.results, a.result)
			if a.result.Country == preferred && p.accepts(a.result) {
				verified++
			}
			// A primary and four backups cover the fast failover fanout.
			if verified >= configgen.ProbeCount {
				break screenLoop
			}
			if next < len(p.candidates) {
				launch()
			}
		}
	}
	// Stable tie-break in subscription order for identical timings.
	byNode := make(map[configgen.Node]engine.Result, len(out.results))
	for _, r := range out.results {
		byNode[r.Node] = r
	}
	rank := len(p.policy.Regions)
	for _, n := range p.candidates {
		r := byNode[n]
		if !p.accepts(r) {
			continue
		}
		pos := slices.Index(p.policy.Regions, r.Country)
		if pos < rank || pos == rank && r.Latency < out.winner.Latency {
			out.winner = r
			rank = pos
		}
	}
	if out.winner.Node.Name == "" {
		out.err = ErrNoCandidate
	}
	return out
}
