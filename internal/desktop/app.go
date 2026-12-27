package desktop

import (
	"context"
	"errors"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/prefs"
	"aisteadyclash/internal/prober"
	"aisteadyclash/internal/scheduler"
	"aisteadyclash/internal/sidecar"
	"aisteadyclash/internal/sysproxy"
)

var ErrBusy = errors.New("有操作正在进行，请稍后重试。")
var ErrStopped = errors.New("客户端已退出。")

type request struct {
	a     Action
	reply chan error
}

// Controls is shared by the native dashboard and the optional HTTP console.
type Controls interface {
	Snapshot() State
	Do(context.Context, Action) error
}

type App struct {
	metrics   metrics
	dir, core string
	notify    func()
	view      atomic.Pointer[view]
	requests  chan request
	done      chan struct{}
}

func New(dir, core string, notify func()) *App {
	if notify == nil {
		notify = func() {}
	}
	app := &App{dir: dir, core: core, notify: notify, requests: make(chan request), done: make(chan struct{})}
	m := manager{App: app, cfg: prefs.Defaults()}
	m.publish(true, nil)
	return app
}

// Once accepted, a request runs to completion even if the tab closes.
// Shutdown cancels all probes, scheduled refreshes and in-progress downloads.
func (app *App) Do(ctx context.Context, a Action) error {
	req := request{a: a, reply: make(chan error, 1)}
	if app.view.Load().Busy {
		return ErrBusy
	}
	select {
	case <-app.done:
		return ErrStopped
	case <-ctx.Done():
		return ctx.Err()
	case app.requests <- req:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-app.done:
		return ErrStopped
	case err := <-req.reply:
		return err
	}
}

type manager struct {
	*App
	ctx               context.Context
	cfg               prefs.Settings
	session           *sidecar.Session
	sch               *scheduler.Scheduler
	cancel            context.CancelFunc
	coreDone, schDone <-chan struct{}
	lease             *sysproxy.Lease
	tun               bool
}

func (app *App) Run(ctx context.Context) (result error) {
	defer close(app.done)
	app.record("客户端启动，等待配置")
	m := &manager{App: app, ctx: ctx, cfg: prefs.Defaults()}
	defer func() {
		result = m.shutdown()
		m.publish(false, result)
	}()
	loaded, err := prefs.Load(app.dir)
	if err != nil {
		err = errors.New("本机设置读取失败，请重新导入订阅。")
	} else {
		m.cfg = loaded
		if loaded.Source != "" {
			m.publish(true, nil)
			err = m.configure(loaded, true)
		}
	}
	debug.FreeOSMemory()
	m.publish(false, err)
	var timer *time.Timer
	var refresh <-chan time.Time
	reset := func() {
		if timer != nil {
			timer.Stop()
		}
		refresh = nil
		if m.cfg.RefreshHours > 0 && m.cfg.Source != "" {
			timer = time.NewTimer(time.Duration(m.cfg.RefreshHours) * time.Hour)
			refresh = timer.C
		}
	}
	reset()
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		var req request
		select {
		case <-ctx.Done():
			return nil
		case <-m.coreDone:
			m.fault()
			continue
		case <-m.schDone:
			m.fault()
			continue
		case <-refresh:
			req.a.Kind = "refresh"
		case req = <-app.requests:
		}
		m.publish(true, nil)
		err = m.apply(req.a)
		label := map[string]string{"save": "应用设置", "refresh": "刷新订阅", "region": "调整锁区", "next": "切换同区节点", "retry": "重新检测", "pick": "指定节点", "system": "调整系统代理", "tun": "调整 TUN 模式"}[req.a.Kind]
		if label != "" {
			if err != nil {
				m.record(label + "失败")
			} else {
				m.record(label + "完成")
			}
		}
		if req.a.Kind == "save" || req.a.Kind == "refresh" {
			reset()
			debug.FreeOSMemory()
		}
		m.publish(false, err)
		if req.reply != nil {
			req.reply <- err
		}
	}
}

func (m *manager) fault() {
	m.record("内核或调度器意外退出")
	if err := m.shutdown(); err != nil {
		m.publish(false, err)
		return
	}
	m.publish(false, errors.New("内核或调度器意外停止，点击刷新订阅重新启动。"))
}

func (m *manager) shutdown() error {
	var err error
	if m.lease != nil {
		err = m.release()
	}
	if m.sch != nil {
		m.cancel()
		<-m.schDone
		if e := m.session.Close(); e != nil && err == nil {
			err = errors.New("内核退出时发生错误，请检查网络状态。")
		}
		m.sch, m.session, m.coreDone, m.schDone = nil, nil, nil, nil
	}
	m.tun = false
	return err
}

func (m *manager) apply(a Action) error {
	p := m.cfg
	switch a.Kind {
	case "save":
		if strings.TrimSpace(a.Source) != "" {
			p.Source = a.Source
		}
		p.Regions, p.Locked, p.Processes, p.RefreshHours, p.DailyAuto, p.MixedPort = a.Regions, a.Locked, a.Processes, a.RefreshHours, a.DailyAuto, a.MixedPort
		clean, err := p.Normalize(m.dir)
		if err != nil {
			return err
		}
		if clean.MixedPort != m.cfg.MixedPort && (m.lease != nil || m.tun) {
			return errors.New("修改端口前请先关闭系统代理和 TUN。")
		}
		if err = m.configure(clean, clean.Source != m.cfg.Source); err != nil {
			return err
		}
		return m.persist()
	case "refresh":
		if p.Source == "" {
			return errors.New("请先填写订阅链接或本地 YAML 文件。")
		}
		return m.configure(p, true)
	}
	if m.sch == nil {
		return errors.New("请先导入订阅并启动内核。")
	}
	switch a.Kind {
	case "region":
		p.Locked = a.Region
		clean, err := p.Normalize(m.dir)
		if err != nil {
			return err
		}
		if err = m.changePolicy(clean); err != nil {
			return err
		}
		m.cfg = clean
		return m.persist()
	case "next":
		return commandError(m.sch.NextInRegion(m.ctx))
	case "pick":
		err := m.sch.Pick(m.ctx, a.Node)
		switch {
		case errors.Is(err, scheduler.ErrBusy):
			return ErrBusy
		case errors.Is(err, scheduler.ErrCooldown):
			return errors.New("该节点仍在冷却中，暂时无法选用。")
		case errors.Is(err, scheduler.ErrNoCandidate):
			return errors.New("该节点未通过双探针或不符合锁区要求。")
		default:
			return commandError(err)
		}
	case "retry":
		return commandError(m.sch.Retry(m.ctx))
	case "system", "tun":
		if a.Enabled == nil {
			return errors.New("缺少开关状态。")
		}
		return m.switchMode(a.Kind, *a.Enabled)
	}
	return errors.New("不支持该操作。")
}

func (m *manager) persist() error {
	if err := prefs.Save(m.dir, m.cfg); err != nil {
		return errors.New("配置已在本次运行中生效，但加密保存失败。请检查目录权限。")
	}
	return nil
}

func (m *manager) changePolicy(p prefs.Settings) error {
	err := m.sch.SetPolicy(m.ctx, policy(p))
	// REJECT is a valid outcome of a successfully applied region lock.
	if errors.Is(err, scheduler.ErrNoCandidate) {
		return nil
	}
	return commandError(err)
}

func (m *manager) configure(p prefs.Settings, fetch bool) error {
	var raw []byte
	if fetch || m.sch == nil {
		src := configgen.Source{Location: p.Source}
		data, err := src.Fetch(m.ctx)
		if err != nil {
			return errors.New("订阅读取失败，请检查 HTTPS 地址或本地文件，大小上限为 4 MiB。")
		}
		raw = data
	}
	if m.sch == nil {
		if err := m.start(p, raw); err != nil {
			return err
		}
	} else {
		old := m.cfg
		if raw != nil || p.DailyAuto != old.DailyAuto || p.MixedPort != old.MixedPort || !slices.Equal(p.Processes, old.Processes) {
			if err := m.reload(p, raw, m.tun); err != nil {
				return err
			}
		}
		if p.Locked != old.Locked || !slices.Equal(p.Regions, old.Regions) {
			if err := m.changePolicy(p); err != nil {
				return err
			}
		}
	}
	m.cfg = p
	return nil
}

func (m *manager) start(p prefs.Settings, raw []byte) error {
	if info, err := os.Stat(m.core); err != nil || !info.Mode().IsRegular() {
		return errors.New("请将官方 mihomo.exe 放在客户端同一目录中。")
	}
	opts := configgen.Defaults()
	opts.MixedPort, opts.Processes, opts.ManualDaily = p.MixedPort, p.Processes, !p.DailyAuto
	s, err := sidecar.Open(m.core, m.dir, opts)
	if err != nil {
		return errors.New("运行目录无法打开，请检查写入权限或退出其他实例。")
	}
	defer func() {
		if m.session != s {
			_ = s.Close()
		}
	}()
	nodes, err := s.Install(m.ctx, raw)
	if err != nil {
		return errors.New("订阅校验失败，请使用包含 proxies 节点列表的 Clash YAML，检查节点名称、类型和参数。")
	}
	var sch *scheduler.Scheduler
	lastPhase, lastRegion := "", ""
	// Notify runs only on the scheduler's event loop, never on its probe workers.
	notify := func() {
		status := sch.Snapshot()
		if status.State != lastPhase || status.Country != lastRegion {
			switch status.State {
			case "locked":
				if lastPhase != "heartbeat" {
					m.record("锁定已验证节点 · " + status.Country)
				}
			case "screening":
				m.record("正在验证出口地区与业务连通性")
			case "recovering":
				m.record("正在寻找同区备用节点")
			case "verifying":
				m.record("正在复核当前线路")
			case "blocked":
				m.record("暂无合规节点，AI 组已阻断")
			}
			lastPhase, lastRegion = status.State, status.Country
		}
		m.notify()
	}
	sch, err = scheduler.New(s, s.Events(), prober.New(s), nodes, scheduler.Options{Policy: policy(p), Notify: notify})
	if err != nil {
		return errors.New("无法创建调度器，请检查地区和节点设置。")
	}
	if err = s.Start(m.ctx); err != nil {
		return errors.New("内核未就绪，请检查混合端口、19090、19100 至 19104 是否被占用。")
	}
	ctx, cancel := context.WithCancel(m.ctx)
	done := make(chan struct{})
	m.session, m.sch, m.cancel, m.coreDone, m.schDone = s, sch, cancel, s.Done(), done
	m.record("Mihomo 启动成功，规则模式生效")
	go func() { defer close(done); _ = sch.Run(ctx) }()
	return nil
}

func (m *manager) reload(p prefs.Settings, raw []byte, tun bool) error {
	mode := configgen.System
	if tun {
		mode = configgen.TUN
	}
	err := m.sch.Refresh(m.ctx, func(ctx context.Context) ([]configgen.Node, error) {
		return m.session.Reconfigure(ctx, raw, mode, p.Processes, p.MixedPort, p.DailyAuto)
	})
	if err != nil && !errors.Is(err, scheduler.ErrNoCandidate) {
		if tun {
			return errors.New("TUN 配置未生效，请检查管理员权限与虚拟网卡冲突。")
		}
		return errors.New("更新未生效，请检查节点列表、端口占用和内核状态。")
	}
	return nil
}

func (m *manager) release() error {
	err := m.lease.Close()
	m.lease = nil
	if err != nil {
		if errors.Is(err, sysproxy.ErrChanged) {
			return errors.New("系统代理已由其他程序更改，保留了外部设置。")
		}
		return errors.New("系统代理还原失败，请使用 AI-SteadyClash.exe -restore-proxy 恢复。")
	}
	return nil
}
func (m *manager) acquire() error {
	lease, err := sysproxy.Enable(m.dir, "127.0.0.1:"+strconv.Itoa(m.cfg.MixedPort))
	if err != nil {
		return errors.New("系统代理接管失败，请检查 PAC、系统策略或其他代理程序。")
	}
	m.lease = lease
	return nil
}

func (m *manager) switchMode(kind string, on bool) error {
	if kind == "system" {
		if (m.lease != nil) == on {
			return nil
		}
		if !on {
			return m.release()
		}
		wasTUN := m.tun
		if wasTUN {
			if err := m.reload(m.cfg, nil, false); err != nil {
				return err
			}
			m.tun = false
		}
		if err := m.acquire(); err != nil {
			if wasTUN && m.reload(m.cfg, nil, true) == nil {
				m.tun = true
			}
			return err
		}
		return nil
	}
	if m.tun == on {
		return nil
	}
	if on && !elevated() {
		return errors.New("安全 TUN 需要管理员权限，请退出客户端后以管理员身份重新运行。")
	}
	if err := m.reload(m.cfg, nil, on); err != nil {
		return err
	}
	m.tun = on
	if on && m.lease != nil {
		return m.release()
	}
	return nil
}
