package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/prober"
	"aisteadyclash/internal/scheduler"
)

const help = "命令  status 查看状态 | nodes 节点体检 | next 同区换线 | region US 锁区 | region auto 自动 | retry 重新核验 | refresh 刷新订阅 | quit 退出"

type liveScheduler interface {
	engine.Scheduler
	Retry(context.Context) error
}

func regionPolicy(list, lock string) (engine.Policy, error) {
	p := engine.Defaults()
	p.Regions = nil
	for c := range strings.SplitSeq(list, ",") {
		code := strings.ToUpper(strings.TrimSpace(c))
		if !prober.ValidCountry(code) {
			return p, errors.New("允许列表必须使用逗号分隔的有效 ISO 两字母国家码")
		}
		if slices.Contains(p.Denied, code) {
			return p, fmt.Errorf("地区 %s 已被禁止", code)
		}
		if !slices.Contains(p.Regions, code) {
			p.Regions = append(p.Regions, code)
		}
	}
	return withRegion(p, lock)
}

func withRegion(p engine.Policy, lock string) (engine.Policy, error) {
	lock = strings.ToUpper(strings.TrimSpace(lock))
	if lock == "AUTO" {
		lock = ""
	}
	if lock != "" && (!slices.Contains(p.Regions, lock) || slices.Contains(p.Denied, lock)) {
		return p, errors.New("只能锁定允许列表中的地区，输入 status 查看列表")
	}
	p.LockedRegion = lock
	return p, nil
}

// EOF is not a stop request. A supervisor with no attached stdin must be
// able to keep the daemon alive. Only the foreground monitor writes output.
func scanCommands(ctx context.Context, in io.Reader) <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(in)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			select {
			case lines <- line:
				if strings.EqualFold(line, "quit") || strings.EqualFold(line, "exit") {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return lines
}

// Keep reads and shutdown responsive while a source fetch or selection is
// pending. There is at most one CLI mutation in flight. Join it and the
// scheduler before returning the system-proxy lease and stopping Mihomo.
func monitor(parent context.Context, sch liveScheduler, coreDone <-chan struct{}, period time.Duration, reload func(context.Context) error, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(parent)
	stopped := make(chan struct{})
	var runErr error
	go func() {
		defer close(stopped)
		runErr = sch.Run(ctx)
	}()
	var task <-chan error
	defer func() {
		cancel()
		<-stopped
		if task != nil {
			<-task
		}
	}()
	commands := scanCommands(ctx, in)
	var timer *time.Timer
	var tick <-chan time.Time
	if period > 0 {
		timer = time.NewTimer(period)
		defer timer.Stop()
		tick = timer.C
	}
	var action string
	for {
		var input string
		select {
		case <-ctx.Done():
			return nil
		case <-coreDone:
			return errors.New("Mihomo 意外退出，已停止调度")
		case <-stopped:
			if ctx.Err() != nil {
				return nil
			}
			if runErr == nil {
				return errors.New("调度器意外停止")
			}
			return fmt.Errorf("调度器已停止，%s", commandError(runErr))
		case err := <-task:
			task = nil
			if err != nil {
				fmt.Fprintf(out, "%s 失败，%s\n", action, commandError(err))
			} else {
				fmt.Fprintf(out, "%s 已完成。\n", action)
				showStatus(out, sch.Snapshot(), false)
			}
			if timer != nil && (action == "refresh" || tick == nil) {
				delay := period
				if action != "refresh" {
					delay = 0
				}
				timer.Reset(delay)
				tick = timer.C
			}
			continue
		case <-tick:
			tick = nil
			if task != nil {
				continue
			}
			input = "refresh"
		case line, ok := <-commands:
			if !ok {
				commands = nil
				continue
			}
			input = line
		}
		args := strings.Fields(input)
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToLower(args[0])
		if cmd == "region" && len(args) != 2 || cmd != "region" && len(args) != 1 {
			fmt.Fprintln(out, help)
			continue
		}
		var run func(context.Context) error
		switch cmd {
		case "quit", "exit":
			return nil
		case "status", "nodes":
			showStatus(out, sch.Snapshot(), cmd == "nodes")
			continue
		case "next":
			run = sch.NextInRegion
		case "retry":
			run = sch.Retry
		case "refresh":
			run = reload
		case "region":
			policy, err := withRegion(sch.Snapshot().Policy, args[1])
			if err != nil {
				fmt.Fprintln(out, err)
				continue
			}
			run = func(ctx context.Context) error { return sch.SetPolicy(ctx, policy) }
		default:
			fmt.Fprintln(out, help)
			continue
		}
		if task != nil {
			fmt.Fprintf(out, "%s 仍在执行，请稍后再试。\n", action)
			continue
		}
		action = cmd
		done := make(chan error, 1)
		task = done
		go func() { done <- run(ctx) }()
	}
}

// Never render arbitrary HTTP, subscription or WebSocket errors.
func commandError(err error) string {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, scheduler.ErrSuperseded):
		return "操作已取消或被新请求替代"
	case errors.Is(err, context.DeadlineExceeded):
		return "请求超时，请检查网络"
	case errors.Is(err, scheduler.ErrNoCandidate):
		return "当前地区没有通过验证的可用节点"
	case errors.Is(err, prober.ErrRoute):
		return "无法使用本机探测通道"
	default:
		return "请检查订阅、内核状态和地区限制"
	}
}
