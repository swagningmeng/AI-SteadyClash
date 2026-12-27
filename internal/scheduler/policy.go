package scheduler

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/prober"
)

type Options struct {
	// Notify is a non-blocking wake-up for event-driven clients such as the tray.
	Notify                     func()
	Policy                     engine.Policy
	Mode                       configgen.Mode
	Heartbeat, Interval, Stall time.Duration
	Cooldown, Retry            time.Duration
}

func normalize(o Options) (Options, error) {
	if o.Mode == "" {
		o.Mode = configgen.System
	}
	if o.Mode != configgen.System && o.Mode != configgen.TUN {
		return o, errors.New("unknown capture mode")
	}
	defaults := []struct {
		d *time.Duration
		v time.Duration
	}{
		{&o.Heartbeat, 120 * time.Second}, {&o.Interval, time.Second}, {&o.Stall, 45 * time.Second},
		{&o.Cooldown, 30 * time.Minute}, {&o.Retry, 10 * time.Second},
	}
	for _, p := range defaults {
		if *p.d == 0 {
			*p.d = p.v
		}
		if *p.d < time.Millisecond {
			return o, errors.New("scheduler intervals must be positive")
		}
	}
	if o.Interval > time.Hour {
		return o, errors.New("snapshot interval exceeds one hour")
	}
	if o.Policy.Regions == nil {
		o.Policy.Regions = engine.Defaults().Regions
	}
	var err error
	o.Policy, err = normalizePolicy(o.Policy)
	return o, err
}

func normalizePolicy(p engine.Policy) (engine.Policy, error) {
	if p.Denied == nil {
		p.Denied = engine.Defaults().Denied
	}
	clean := func(in []string) ([]string, error) {
		out := make([]string, 0, len(in))
		for _, code := range in {
			code = strings.ToUpper(strings.TrimSpace(code))
			if !prober.ValidCountry(code) {
				return nil, fmt.Errorf("invalid ISO country code %q", code)
			}
			if !slices.Contains(out, code) {
				out = append(out, code)
			}
		}
		return out, nil
	}
	var err error
	if p.Regions, err = clean(p.Regions); err != nil {
		return p, err
	}
	if len(p.Regions) == 0 {
		return p, errors.New("at least one allowed region is required")
	}
	if p.Denied, err = clean(p.Denied); err != nil {
		return p, err
	}
	for _, code := range p.Regions {
		if slices.Contains(p.Denied, code) {
			return p, fmt.Errorf("region %s is denied", code)
		}
	}
	p.LockedRegion = strings.ToUpper(strings.TrimSpace(p.LockedRegion))
	if p.LockedRegion != "" && !slices.Contains(p.Regions, p.LockedRegion) {
		return p, errors.New("region lock must be in the allowed list")
	}
	return p, nil
}

func allowed(p engine.Policy, code string) bool {
	return code != "" && (p.LockedRegion == "" || p.LockedRegion == code) && slices.Contains(p.Regions, code) && !slices.Contains(p.Denied, code)
}

func validNodes(nodes []configgen.Node) error {
	seen := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		if n.Name == "" || n.Name == configgen.Blocked || seen[n.Name] {
			return errors.New("invalid or duplicate node")
		}
		seen[n.Name] = true
	}
	return nil
}
