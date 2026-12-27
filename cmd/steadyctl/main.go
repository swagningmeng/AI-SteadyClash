// steadyctl compiles a subscription or runs a supervised local AI proxy.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/prober"
	"aisteadyclash/internal/scheduler"
	"aisteadyclash/internal/sidecar"
	"aisteadyclash/internal/sysproxy"
)

func main() {
	// A GC target, not a hard limit on process working set or on the child.
	debug.SetMemoryLimit(12 << 20)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "steadyctl:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) (err error) {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	o := configgen.Defaults()
	var source configgen.Source
	var mode, dir, core, regions, region string
	var serve, system, restore bool
	var period time.Duration
	flag.StringVar(&source.Location, "source", "", "本地 Clash YAML 或 HTTPS 订阅，默认读取环境变量 AI_STEADY_SOURCE")
	flag.StringVar(&core, "core", filepath.Join(filepath.Dir(exe), "mihomo.exe"), "Mihomo 官方内核文件")
	flag.StringVar(&dir, "dir", filepath.Join(home, "AI-SteadyClash"), "私有运行配置目录")
	flag.StringVar(&mode, "mode", string(o.Mode), "system 或 tun，命令未带 -run 时仅校验配置")
	flag.StringVar(&regions, "regions", strings.Join(engine.Defaults().Regions, ","), "允许的 ISO 国家码，按优先顺序用逗号分隔")
	flag.StringVar(&region, "region", "", "锁定允许列表中的单一地区，例如 US。默认 auto")
	flag.Func("process", "额外的 .exe 进程名，可重复指定", func(v string) error { o.Processes = append(o.Processes, v); return nil })
	flag.IntVar(&o.MixedPort, "mixed-port", o.MixedPort, "本地 HTTP/SOCKS 混合代理端口")
	flag.IntVar(&o.ControllerPort, "controller-port", o.ControllerPort, "本地 Mihomo 控制器端口")
	flag.IntVar(&o.ProbeBase, "probe-base", o.ProbeBase, "本地五路探测代理的起始端口")
	flag.BoolVar(&o.ManualDaily, "manual-daily", false, "停用日常分流组的后台测速")
	flag.BoolVar(&serve, "run", false, "校验后运行内核和调度器，输入 quit 或按 Ctrl+C 退出")
	flag.BoolVar(&system, "system-proxy", false, "临时接管当前用户系统代理，需同时指定 -run -mode system")
	flag.BoolVar(&restore, "restore-proxy", false, "恢复异常中止前的系统代理设置并退出")
	flag.DurationVar(&period, "refresh", 0, "可选的订阅刷新间隔，例如 6h，配合 -run 使用")
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("存在多余参数，请运行 steadyctl -help 查看用法")
	}
	if restore {
		if serve || system {
			return errors.New("请单独使用 -restore-proxy 恢复系统代理")
		}
		return sysproxy.Restore(dir)
	}
	if source.Location == "" {
		source.Location = os.Getenv("AI_STEADY_SOURCE")
	}
	if source.Location == "" {
		return errors.New("请指定 -source 或设置环境变量 AI_STEADY_SOURCE")
	}
	policy, err := regionPolicy(regions, region)
	if err != nil {
		return err
	}
	o.Mode = configgen.Mode(mode)
	if system && (!serve || o.Mode != configgen.System) {
		return errors.New("使用 -system-proxy 时请指定 -run -mode system")
	}
	if period < 0 || (period > 0 && !serve) {
		return errors.New("-refresh 请使用正数时长并配合 -run，设为 0 可关闭")
	}
	if !strings.Contains(source.Location, "://") {
		in, err := filepath.Abs(source.Location)
		if err != nil {
			return err
		}
		out, err := filepath.Abs(filepath.Join(dir, configgen.RuntimeName))
		if err != nil {
			return err
		}
		if strings.EqualFold(in, out) {
			return errors.New("订阅源与生成的配置文件不能是同一文件")
		}
	}
	s, err := sidecar.Open(core, dir, o)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	nodes, err := install(ctx, s, source)
	if err != nil {
		return err
	}
	fmt.Printf("通过 mihomo -t，已写入 %s（%d 个节点）\n", s.Path(), len(nodes))
	if !serve {
		return nil
	}
	sch, err := scheduler.New(s, s.Events(), prober.New(s), nodes, scheduler.Options{Policy: policy, Mode: o.Mode})
	if err != nil {
		return err
	}
	if err = s.Start(ctx); err != nil {
		return err
	}
	if system {
		lease, e := sysproxy.Enable(dir, o.Mixed())
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, lease.Close()) }()
	}
	fmt.Printf("本机混合端口 %s，模式 %s，接管系统代理 %t\n", o.Mixed(), o.Mode, system)
	fmt.Println("正在核验出口，合格节点选定前 AI 组保持 REJECT。")
	fmt.Println(help)
	// Release the YAML parser's short-lived buffers once, before sleeping.
	debug.FreeOSMemory()
	reload := func(ctx context.Context) error {
		defer debug.FreeOSMemory()
		raw, err := source.Fetch(ctx)
		if err != nil {
			return err
		}
		return sch.Refresh(ctx, func(ctx context.Context) ([]configgen.Node, error) {
			return s.Refresh(ctx, raw, o.Mode, o.Processes)
		})
	}
	return monitor(ctx, sch, s.Done(), period, reload, os.Stdin, os.Stdout)
}

// Keep the raw YAML out of the long-lived monitor frame.
func install(ctx context.Context, s *sidecar.Session, source configgen.Source) ([]configgen.Node, error) {
	raw, err := source.Fetch(ctx)
	if err != nil {
		return nil, err
	}
	return s.Install(ctx, raw)
}
