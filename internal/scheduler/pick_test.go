package scheduler

import (
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/prober"
)

func TestPickRechecksOnlyRequestedNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "US", ms: 1}, measurement{loc: "JP"}, measurement{loc: "US", ms: 2})
		ctx := t.Context()
		r.expect(t, "N00")
		before := r.f.calls.Load()
		if err := r.Pick(ctx, "unknown"); !errors.Is(err, ErrNoCandidate) || r.f.calls.Load() != before {
			t.Fatal("unknown node triggered probes", err)
		}
		for _, failed := range []measurement{{loc: "HK"}, {loc: "RU"}, {loc: "JP", err: prober.ErrDenied}} {
			r.f.table["N01"] = failed
			if err := r.Pick(ctx, "N01"); !errors.Is(err, ErrNoCandidate) {
				t.Fatal("accepted restricted or failing target", err)
			}
			r.expect(t, "N00")
		}
		p := engine.Defaults()
		p.LockedRegion = "US"
		if err := r.SetPolicy(ctx, p); err != nil {
			t.Fatal(err)
		}
		r.f.table["N01"] = measurement{loc: "JP"}
		if err := r.Pick(ctx, "N01"); !errors.Is(err, ErrNoCandidate) {
			t.Fatal("bypassed explicit region lock", err)
		}
		r.expect(t, "N00")
		if err := r.SetPolicy(ctx, engine.Defaults()); err != nil {
			t.Fatal(err)
		}
		if err := r.Pick(ctx, "N01"); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N01")
		if r.Snapshot().Country != "JP" || len(r.Snapshot().Cooldowns) != 0 || len(r.core.closed) != 0 ||
			!slices.Equal(r.core.selectedNames, []string{"N00", "N01"}) || r.f.calls.Load() != before+5 {
			t.Fatal("unexpected side effects or extra probes")
		}
	})
}

func TestRecheckingCurrentPickBlocksDrift(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "US"})
		r.expect(t, "N00")
		r.f.table["N00"] = measurement{loc: "HK"}
		if err := r.Pick(t.Context(), "N00"); !errors.Is(err, ErrNoCandidate) {
			t.Fatal(err)
		}
		r.expect(t, "")
	})
}

func TestPickBlockedAndCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "CN"}, measurement{loc: "MO"})
		ctx := t.Context()
		if err := r.Pick(ctx, "N01"); !errors.Is(err, ErrNoCandidate) || r.Snapshot().State != "blocked" {
			t.Fatal("failed pick left blocked state", err)
		}
		r.expect(t, "")
		r.f.table["N00"] = measurement{loc: "US"}
		r.f.table["N01"] = measurement{loc: "US"}
		if err := r.Pick(ctx, "N00"); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N00")
		// A newly imported node has no stale cached region classification.
		nodes := slices.Clone(r.nodes)
		nodes[1].Fingerprint[0]++
		if err := r.SetNodes(ctx, nodes); err != nil {
			t.Fatal(err)
		}
		if err := r.NextInRegion(ctx); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N01")
		before := r.f.calls.Load()
		if err := r.Pick(ctx, "N00"); !errors.Is(err, ErrCooldown) || r.f.calls.Load() != before {
			t.Fatal("manual cooling period ignored", err)
		}
		time.Sleep(30 * time.Minute)
		if err := r.Pick(ctx, "N00"); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N00")
	})
}

func TestPickBusyAndInvalidation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := setup(t, measurement{loc: "US"}, measurement{loc: "JP"})
		ctx := t.Context()
		r.f.table["N01"] = measurement{loc: "JP", wait: time.Second}
		results := make(chan error, 1)
		begin := func() {
			go func() { results <- r.Pick(ctx, "N01") }()
			synctest.Wait()
			if r.Snapshot().State != manual {
				t.Fatal("missing switching state")
			}
		}
		begin()
		for _, err := range []error{r.Pick(ctx, "N00"), r.NextInRegion(ctx), r.Retry(ctx)} {
			if !errors.Is(err, ErrBusy) {
				t.Fatal("concurrent command interrupted verification", err)
			}
		}
		p := engine.Defaults()
		p.LockedRegion = "US"
		if err := r.SetPolicy(ctx, p); err != nil || !errors.Is(<-results, ErrSuperseded) {
			t.Fatal("policy did not cancel pick", err)
		}
		r.expect(t, "N00")
		if err := r.SetPolicy(ctx, engine.Defaults()); err != nil {
			t.Fatal(err)
		}
		begin()
		nodes := slices.Clone(r.nodes)
		nodes[1].Fingerprint[0] = 43
		if err := r.SetNodes(ctx, nodes); err != nil || !errors.Is(<-results, ErrSuperseded) {
			t.Fatal("inventory did not cancel stale pick", err)
		}
		r.expect(t, "N00")
		if err := r.Pick(ctx, "N01"); err != nil {
			t.Fatal(err)
		}
		r.expect(t, "N01")
		if r.core.selectedNode != nodes[1] {
			t.Fatal("selected a stale fingerprint")
		}
	})
}
