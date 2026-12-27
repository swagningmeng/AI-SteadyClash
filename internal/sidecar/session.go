// Package sidecar serializes changes to the core, without putting an HTTP
// round trip or a timer on the data path of ordinary connections.
package sidecar

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/mihomo"
)

type Session struct {
	mu        sync.RWMutex
	selection sync.Mutex
	guard     *os.File
	proc      *mihomo.Process
	api       *mihomo.Client
	path      string
	opts      configgen.Options
	hash      [32]byte
	nodes     []configgen.Node
	lanes     chan configgen.Lane
}

var _ engine.Router = (*Session)(nil)
var _ engine.Telemetry = (*mihomo.Client)(nil)

// Open reserves the state directory for this session. Call Close even when
// validation or startup fails. Each session should use fresh Defaults.
func Open(executable, dir string, options configgen.Options) (*Session, error) {
	if dir == "" {
		return nil, errors.New("a private state directory is required")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	api, err := mihomo.NewClient(options.Controller(), options.Secret)
	if err != nil {
		return nil, err
	}
	guard, err := reserve(filepath.Join(dir, ".instance.lock"))
	if err != nil {
		api.Close()
		return nil, fmt.Errorf("cannot reserve state directory (already running?): %w", err)
	}
	s := &Session{api: api, guard: guard, opts: options, lanes: make(chan configgen.Lane, configgen.ProbeCount),
		path: filepath.Join(dir, configgen.RuntimeName), proc: &mihomo.Process{Executable: executable, Dir: dir}}
	s.opts.Processes = slices.Clone(options.Processes)
	for _, l := range options.Lanes() {
		s.lanes <- l
	}
	return s, nil
}

func (s *Session) Path() string             { return s.path }
func (s *Session) Events() engine.Telemetry { return s.api }
func (s *Session) Done() <-chan struct{}    { return s.proc.Done() }
func (s *Session) Wait() error              { return s.proc.Wait() }

func (s *Session) stage(ctx context.Context, cfg configgen.Config) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return cfg.Stage(ctx, s.proc.Dir, s.proc)
}

// Install only validates and publishes a cold-start file. Start and Refresh
// are separate so that checking a TUN configuration cannot enable a TUN.
func (s *Session) Install(ctx context.Context, raw []byte) ([]configgen.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guard == nil || s.proc.Done() != nil {
		return nil, errors.New("installation requires an open, unstarted session")
	}
	cfg, err := configgen.Compile(raw, s.opts)
	if err != nil {
		return nil, err
	}
	file, err := s.stage(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer os.Remove(file)
	if err = os.Rename(file, s.path); err != nil {
		return nil, err
	}
	s.hash = sha256.Sum256(cfg.YAML)
	s.nodes = cfg.Nodes
	return slices.Clone(s.nodes), nil
}

// Start uses ctx for readiness only. The session owns the child until Close,
// so orderly shutdown can disable the TUN before releasing the Windows job.
func (s *Session) Start(ctx context.Context) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guard == nil || len(s.nodes) == 0 || s.proc.Done() != nil {
		return errors.New("start requires a freshly installed session")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	addresses := []string{s.opts.Controller(), s.opts.Mixed()}
	for _, l := range s.opts.Lanes() {
		addresses = append(addresses, l.Address)
	}
	for _, addr := range addresses {
		ln, err := net.Listen("tcp4", addr)
		if err != nil {
			return fmt.Errorf("required local port unavailable: %w", err)
		}
		ln.Close()
	}
	if err := s.proc.Start(context.Background(), s.path); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.stopCore())
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	retry := time.NewTicker(80 * time.Millisecond)
	defer retry.Stop()
	for {
		if _, err := s.api.Version(ctx); err == nil {
			if err = s.verify(ctx, s.opts, configgen.Blocked); err == nil {
				return nil
			}
			if ctx.Err() != nil {
				break
			}
		}
		select {
		case <-s.proc.Done():
			return fmt.Errorf("mihomo stopped during startup: %v", s.proc.Wait())
		case <-ctx.Done():
			return fmt.Errorf("mihomo startup: check listener ports and TUN privileges: %w", ctx.Err())
		case <-retry.C:
		}
	}
	return fmt.Errorf("mihomo startup: %w", ctx.Err())
}

func (s *Session) verify(ctx context.Context, opts configgen.Options, expected string) error {
	if err := s.api.VerifySettings(ctx, opts.MixedPort, opts.Mode == configgen.TUN); err != nil {
		return err
	}
	current, err := s.api.Current(ctx, configgen.AIGroup)
	if err != nil {
		return err
	}
	if current != expected {
		return errors.New("unexpected AI selector after configuration load")
	}
	for _, l := range s.opts.Lanes() {
		c, err := (&net.Dialer{Timeout: 300 * time.Millisecond}).DialContext(ctx, "tcp4", l.Address)
		if err != nil {
			return fmt.Errorf("local probe listener: %w", err)
		}
		c.Close()
	}
	return nil
}

func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guard == nil {
		return nil
	}
	err := s.stopCore()
	s.api.Close()
	err = errors.Join(err, s.guard.Close())
	s.guard = nil
	return err
}

func (s *Session) stopCore() error {
	var err error
	if s.proc.PID() != 0 && s.opts.Mode == configgen.TUN {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err = s.api.DisableTUN(ctx)
		cancel()
	}
	return errors.Join(err, s.proc.Stop())
}
