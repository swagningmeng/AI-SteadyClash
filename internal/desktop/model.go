// Package desktop is the single owner of the running core, proxy lease and
// per-user preferences. The browser never sees a controller credential.
package desktop

import (
	"errors"
	"slices"
	"strings"
	"time"

	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/prefs"
	"aisteadyclash/internal/scheduler"
)

type Action struct {
	Node         string   `json:"node"`
	Kind         string   `json:"action"`
	Source       string   `json:"source"`
	Regions      []string `json:"regions"`
	Locked       string   `json:"locked"`
	Processes    []string `json:"processes"`
	RefreshHours int      `json:"refreshHours"`
	DailyAuto    bool     `json:"dailyAuto"`
	MixedPort    int      `json:"mixedPort"`
	Enabled      *bool    `json:"enabled"`
	Region       string   `json:"region"`
}

type State struct {
	Configured   bool        `json:"configured"`
	Running      bool        `json:"running"`
	Busy         bool        `json:"busy"`
	Error        string      `json:"error"`
	SourceKind   string      `json:"sourceKind"`
	Regions      []string    `json:"regions"`
	Locked       string      `json:"locked"`
	Processes    []string    `json:"processes"`
	RefreshHours int         `json:"refreshHours"`
	DailyAuto    bool        `json:"dailyAuto"`
	MixedPort    int         `json:"mixedPort"`
	System       bool        `json:"system"`
	TUN          bool        `json:"tun"`
	Phase        string      `json:"state"`
	Current      string      `json:"current"`
	Country      string      `json:"country"`
	Active       bool        `json:"active"`
	ChangedAt    string      `json:"changedAt"`
	Candidates   []Candidate `json:"candidates"`
}

type Candidate struct {
	Protocol      string `json:"protocol"`
	UDP           bool   `json:"udp"`
	Name          string `json:"name"`
	Country       string `json:"country"`
	LatencyMS     int64  `json:"latencyMs"`
	Trace         bool   `json:"trace"`
	OpenAI        bool   `json:"openai"`
	Google        bool   `json:"google"`
	CheckedAt     string `json:"checkedAt"`
	Reason        string `json:"reason"`
	CooldownUntil string `json:"cooldownUntil"`
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func reason(s string) string {
	switch {
	case s == "":
		return ""
	case strings.Contains(s, "exit country"):
		return "出口地区发生变化"
	case strings.Contains(s, "access denied"):
		return "被拒绝或触发验证"
	case strings.Contains(s, "route unavailable"):
		return "探测通道暂不可用"
	case strings.Contains(s, "country"):
		return "出口国家码无效"
	case strings.Contains(s, "Google"):
		return "Google 网关未通过"
	case strings.Contains(s, "ChatGPT"):
		return "ChatGPT 响应头未通过"
	case strings.Contains(s, "trace"):
		return "出口检测失败"
	case strings.Contains(s, "deadline"):
		return "请求超时"
	default:
		return "探测未通过"
	}
}

type view struct {
	State
	scheduler *scheduler.Scheduler
	feed      engine.Telemetry
}

// The public snapshot is built from an allowlist, never by serializing prefs.
func (app *App) Snapshot() State {
	v := app.view.Load()
	st := v.State
	st.Regions = slices.Clone(st.Regions)
	st.Processes = slices.Clone(st.Processes)
	if v.scheduler == nil {
		return st
	}
	s := v.scheduler.Snapshot()
	st.Phase, st.Current, st.Country, st.Active, st.ChangedAt = s.State, s.Current, s.Country, s.Active, stamp(s.ChangedAt)
	if st.Error == "" && s.LastError != "" {
		switch {
		case s.State == "blocked":
			st.Error = "没有符合地区要求且通过双探针的节点，AI 流量已阻断。"
		case strings.Contains(s.LastError, "cleanup"):
			st.Error = "已切换节点，部分卡死连接未清理。"
		default:
			st.Error = "本轮检测未找到可用替补，已保留原节点。"
		}
	}
	st.Candidates = make([]Candidate, 0, len(s.Candidates))
	for _, r := range s.Candidates {
		st.Candidates = append(st.Candidates, Candidate{Name: r.Node.Name, Protocol: r.Node.Protocol, UDP: r.Node.UDP, Country: r.Country, LatencyMS: r.Latency.Milliseconds(), Trace: r.TraceOK,
			OpenAI: r.OpenAIOK, Google: r.GoogleOK, CheckedAt: stamp(r.CheckedAt), Reason: reason(r.Reason), CooldownUntil: stamp(s.Cooldowns[r.Node.Name])})
	}
	return st
}
func (m *manager) publish(busy bool, err error) {
	p := m.cfg
	st := State{Configured: p.Source != "", Running: m.sch != nil, Busy: busy, Regions: p.Regions, Locked: p.Locked, Processes: p.Processes, RefreshHours: p.RefreshHours,
		DailyAuto: p.DailyAuto, MixedPort: p.MixedPort, System: m.lease != nil, TUN: m.tun, Phase: "stopped", Candidates: []Candidate{}}
	if st.Configured {
		st.SourceKind = "file"
		if strings.HasPrefix(strings.ToLower(p.Source), "https://") {
			st.SourceKind = "https"
		}
	}
	if err != nil {
		st.Error = err.Error()
	}
	v := &view{State: st, scheduler: m.sch}
	if m.session != nil {
		v.feed = m.session.Events()
	}
	m.view.Store(v)
	m.notify()
}
func policy(p prefs.Settings) engine.Policy {
	return engine.Policy{Regions: p.Regions, LockedRegion: p.Locked}
}
func commandError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, scheduler.ErrNoCandidate):
		return errors.New("没有通过检测的同区候选节点，请检查节点或更改允许地区。")
	case errors.Is(err, scheduler.ErrSuperseded):
		return errors.New("检测已被新的指令替代。")
	default:
		return errors.New("内核没有完成操作，请刷新订阅后重试。")
	}
}
