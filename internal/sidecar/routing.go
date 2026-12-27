package sidecar

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"time"

	"aisteadyclash/internal/configgen"
)

var errStopped = errors.New("mihomo session is not running")
var errStale = errors.New("unknown or changed node; screen candidates again")

func (s *Session) Current(ctx context.Context) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.proc.PID() == 0 {
		return "", errStopped
	}
	return s.api.Current(ctx, configgen.AIGroup)
}

// Lock must receive a node from the latest inventory. A zero Node resets the
// selector to REJECT. Only the scheduler may decide that a node is qualified.
func (s *Session) Lock(ctx context.Context, node configgen.Node) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.selection.Lock()
	defer s.selection.Unlock()
	if s.proc.PID() == 0 {
		return errStopped
	}
	target := node.Name
	if node == (configgen.Node{}) {
		target = configgen.Blocked
	} else if !slices.Contains(s.nodes, node) {
		return errStale
	}
	return s.api.Select(ctx, configgen.AIGroup, target)
}

// WithProbe reserves one isolated selector through the whole HTTP exchange.
// Reload must wait for in-flight probes. Switching AI does not wait for them.
func (s *Session) WithProbe(ctx context.Context, node configgen.Node, run func(*url.URL) error) error {
	if run == nil {
		return errors.New("nil probe callback")
	}
	var l configgen.Lane
	select {
	case <-ctx.Done():
		return ctx.Err()
	case l = <-s.lanes:
	}
	defer func() { s.lanes <- l }()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.proc.PID() == 0 {
		return errStopped
	}
	if !slices.Contains(s.nodes, node) {
		return errStale
	}
	if err := s.api.Select(ctx, l.Group, node.Name); err != nil {
		return err
	}
	return run(l.URL())
}

// CloseStalled intersects a caller's explicit stalled IDs with a new snapshot.
// Old AI streams that are still healthy and unrelated connections are preserved.
func (s *Session) CloseStalled(ctx context.Context, old string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.selection.Lock()
	defer s.selection.Unlock()
	if s.proc.PID() == 0 {
		return errStopped
	}
	now, err := s.api.Current(ctx, configgen.AIGroup)
	if err != nil {
		return err
	}
	if old == "" || old == now || old == configgen.Blocked || now == configgen.Blocked {
		return errors.New("cleanup requires a successful change of AI node")
	}
	snapshot, err := s.api.Connections(ctx)
	if err != nil {
		return err
	}
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	for _, c := range snapshot {
		if wanted[c.ID] && c.OnRoute(configgen.AIGroup, old) {
			if err = s.api.CloseConnection(ctx, c.ID); err != nil {
				return err
			}
			delete(wanted, c.ID)
		}
	}
	return nil
}

// Refresh is also the core-side switch for modes and process lists. It never
// modifies Windows proxy settings. The owner coordinates that separate lease.
func (s *Session) Refresh(ctx context.Context, raw []byte, mode configgen.Mode, processes []string) ([]configgen.Node, error) {
	return s.reconfigure(ctx, raw, mode, processes, 0, false)
}

// Reconfigure updates only user-facing listener and policy options. With nil
// input reuse the last authenticated file without re-fetching a subscription.
func (s *Session) Reconfigure(ctx context.Context, raw []byte, mode configgen.Mode, processes []string, mixed int, dailyAuto bool) ([]configgen.Node, error) {
	if mixed < 1 || mixed > 65535 {
		return nil, errors.New("invalid port")
	}
	return s.reconfigure(ctx, raw, mode, processes, mixed, dailyAuto)
}

func (s *Session) reconfigure(ctx context.Context, raw []byte, mode configgen.Mode, processes []string, mixed int, dailyAuto bool) ([]configgen.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proc.PID() == 0 {
		return nil, errStopped
	}
	opts := s.opts
	opts.Mode = mode
	if mixed != 0 {
		opts.MixedPort, opts.ManualDaily = mixed, !dailyAuto
		if mixed != s.opts.MixedPort {
			ln, err := net.Listen("tcp4", opts.Mixed())
			if err != nil {
				return nil, fmt.Errorf("required local port unavailable: %w", err)
			}
			ln.Close()
		}
		if raw == nil {
			data, err := os.ReadFile(s.path)
			if err != nil || sha256.Sum256(data) != s.hash {
				return nil, errors.New("runtime configuration changed on disk")
			}
			raw = data
		}
	}
	opts.Processes = slices.Clone(processes)
	current, err := s.api.Current(ctx, configgen.AIGroup)
	if err != nil {
		return nil, err
	}
	var prior configgen.Node
	for _, n := range s.nodes {
		if n.Name == current {
			prior = n
			break
		}
	}
	cfg, err := configgen.CompileRefresh(raw, opts, prior)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(cfg.YAML)
	if hash == s.hash {
		return slices.Clone(s.nodes), nil
	}
	file, err := s.stage(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer os.Remove(file)
	candidate, expected := file, configgen.Blocked
	if cfg.LiveYAML != nil {
		candidate, err = s.stage(ctx, configgen.Config{YAML: cfg.LiveYAML})
		if err != nil {
			return nil, err
		}
		defer os.Remove(candidate)
		expected = prior.Name
	}
	// The active file stays unchanged until the candidate is accepted, listeners
	// confirmed and any unchanged selection restored. On-disk cold boot is blocked.
	if err = s.activate(ctx, candidate, opts, expected); err == nil {
		err = os.Rename(file, s.path)
	}
	if err != nil {
		recovery, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rollback := s.activate(recovery, s.path, s.opts, configgen.Blocked)
		if rollback == nil && prior.Name != "" {
			rollback = s.api.Select(recovery, configgen.AIGroup, prior.Name)
		}
		if rollback != nil {
			// If the running policy cannot be established, do not continue forwarding.
			if mode == configgen.TUN || s.opts.Mode == configgen.TUN {
				_ = s.api.DisableTUN(recovery)
			}
			stopErr := s.proc.Stop()
			return nil, errors.Join(err, fmt.Errorf("recovery failed, core stopped: %w", rollback), stopErr)
		}
		return nil, fmt.Errorf("refresh rolled back: %w", err)
	}
	s.opts, s.nodes, s.hash = opts, cfg.Nodes, hash
	return slices.Clone(s.nodes), nil
}

func (s *Session) activate(ctx context.Context, file string, options configgen.Options, expected string) error {
	if err := s.api.Reload(ctx, file); err != nil {
		return err
	}
	return s.verify(ctx, options, expected)
}
