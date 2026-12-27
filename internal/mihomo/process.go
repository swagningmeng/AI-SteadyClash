package mihomo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Process owns one sidecar at a time. Configure the paths before first use.
// All relative paths are resolved against the caller's working directory.
// Never copy a Process after first use.
type Process struct {
	Executable string
	Dir        string

	mu  sync.Mutex
	run *processRun
}

type processRun struct {
	pid    int
	cancel context.CancelFunc
	done   chan struct{}
	err    error // published by closing done
}

// Check runs the core's own parser in a separate, short-lived process.
// Neither check nor start forwards raw core diagnostics: parser errors can
// include credentials and subscription data.
func (p *Process) Check(ctx context.Context, configPath string) error {
	_, wait, err := p.launch(ctx, configPath, true)
	if err == nil {
		err = wait()
	}
	if err != nil {
		return fmt.Errorf("mihomo -t: %w", err)
	}
	return nil
}

// Start returns after process creation. The controller can take longer to
// become ready. The context must live for the entire lifetime of the core.
func (p *Process) Start(ctx context.Context, configPath string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run != nil {
		select {
		case <-p.run.done:
		default:
			return errors.New("mihomo is already running")
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	pid, wait, err := p.launch(ctx, configPath, false)
	if err != nil {
		cancel()
		return fmt.Errorf("start mihomo: %w", err)
	}
	r := &processRun{pid: pid, cancel: cancel, done: make(chan struct{})}
	p.run = r
	go func() {
		r.err = wait()
		cancel()
		close(r.done)
	}()
	return nil
}

// Done returns a channel closed when the latest successful Start finishes,
// or nil before the first start.
func (p *Process) Done() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run == nil {
		return nil
	}
	return p.run.done
}

// PID returns the running child's PID, or zero.
func (p *Process) PID() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run == nil {
		return 0
	}
	select {
	case <-p.run.done:
		return 0
	default:
		return p.run.pid
	}
}

// Wait reports the latest run's exit status. A request to stop is reported
// as context.Canceled. Multiple callers can wait for the same run.
func (p *Process) Wait() error {
	p.mu.Lock()
	r := p.run
	p.mu.Unlock()
	if r == nil {
		return errors.New("mihomo has not been started")
	}
	<-r.done
	return r.err
}

// Stop is idempotent and waits for process handles to be released.
func (p *Process) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.run == nil {
		return nil
	}
	select {
	case <-p.run.done:
		return nil
	default:
	}
	p.run.cancel()
	<-p.run.done
	if errors.Is(p.run.err, context.Canceled) || errors.Is(p.run.err, context.DeadlineExceeded) {
		return nil
	}
	return p.run.err
}

func (p *Process) launch(ctx context.Context, configPath string, check bool) (int, func() error, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	// Resolve explicit paths instead of searching PATH or using a shell.
	// Refuse a missing config before Mihomo can create a default one.
	paths := []string{p.Executable, p.Dir, configPath}
	for i, path := range paths {
		if path == "" {
			return 0, nil, errors.New("executable, working directory and configuration are required")
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return 0, nil, err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return 0, nil, err
		}
		if i == 1 && !info.IsDir() {
			return 0, nil, errors.New("mihomo working directory is not a directory")
		}
		if i != 1 && (!info.Mode().IsRegular() || info.Size() == 0) {
			return 0, nil, errors.New("expected nonempty executable and configuration files")
		}
		paths[i] = abs
	}
	args := []string{paths[0], "-d", paths[1], "-f", paths[2]}
	if check {
		args = append(args, "-t")
	}
	pid, wait, err := startCore(ctx, paths[1], args, coreEnvironment())
	if err != nil {
		return 0, nil, err
	}
	return pid, func() error {
		err := wait()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}, nil
}

// Do not inherit CLASH_CONFIG_STRING, CLASH_OVERRIDE_*, CLASH_POST_UP/DOWN,
// unsafe path overrides, subscription credentials or daemon-specific Go limits.
func coreEnvironment() []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "APPDATA", "LOCALAPPDATA",
			"USERPROFILE", "TEMP", "TMP", "TMPDIR", "HOME", "LANG", "TZ":
			env = append(env, entry)
		}
	}
	return env
}
